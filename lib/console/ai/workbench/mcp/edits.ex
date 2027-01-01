defmodule Console.AI.Workbench.MCP.Edits do
  @moduledoc """
  The workbench MCP server's edit tools: kubernetes updates, deletes, node drains and pod execs, the workbench's
  function tools, and the tools its MCP servers don't mark read-only.  In the agent loop each of these parks a `WorkbenchJobActivity` for approval; an MCP session has no
  job, so every call here is gated on a console-owned `Console.AI.Workbench.MCP.Approvals` record instead, raised as
  an interaction on the caller's devbox thread or as an MCP elicitation, and run by console once it's approved.

  Policy approvals (a workbench policy returning `approve`) don't skip the human here, and neither does a devbox's
  autonomy level: the approval is decided in console by a user, whatever the calling agent is allowed to do on its
  own.  Policy denials still apply.
  """
  alias Console.AI.Tool
  alias Console.AI.Workbench.Tools
  alias Console.Repo
  alias Console.AI.Workbench.MCP.{Approvals, Toolset}
  alias Console.AI.Workbench.MCP.Toolset.Proxied
  alias Console.AI.Tools.Workbench.MCP, as: MCPTool
  alias Console.AI.Tools.Workbench.{FunctionCall, KubeDrain, KubeRequest, KubeShell}
  alias Console.AI.Tools.Workbench.Infrastructure.{KubeDelete, KubeExec, KubeUpdate}
  alias Console.AI.Tools.Workbench.Infrastructure.KubeDrain, as: KubeDrainTool
  alias Console.Deployments.Policies
  alias Console.Schema.{DevboxInstanceSession, User, Workbench, WorkbenchJob, WorkbenchMcpApproval}
  alias Kube.Utils, as: KUtils

  @kube [KubeUpdate, KubeDelete, KubeExec, KubeDrainTool]

  @type ctx :: %{
    required(:workbench) => Workbench.t,
    required(:user) => User.t,
    required(:arguments) => map,
    optional(:instance_id) => binary | nil,
    optional(:session_id) => binary | nil,
    optional(:mcp_session_id) => binary | nil,
    optional(:elicit) => (WorkbenchMcpApproval.t, binary, map -> :ok | {:error, term}) | nil,
    optional(:on_output) => (binary, non_neg_integer -> term) | nil
  }

  # How long a devbox call holds for its approval, so the outcome comes back as the call's own result rather than a
  # later prompt.  Each agent's MCP client enforces its own per-call limit, and the call must also fit, with a pod exec
  # of up to 30 minutes after it, in the transport's request timeout (ConsoleWeb.Plugs.WorkbenchMCP, 45 minutes):
  #   * claude: a 5 minute idle limit, which progress resets (Approvals sends a heartbeat), and a ~28 hour hard one
  #   * codex: a 5 minute hard limit (codex-rs DEFAULT_TOOL_TIMEOUT) that codex-acp gives no way to raise
  # Anything else keeps the short window until its limits are known.  A call the agent abandons is cancelled, and the
  # outcome then goes to the thread as before.
  @agent_windows %{claude: :timer.minutes(14), codex: :timer.seconds(270)}
  @devbox_window :timer.seconds(45)

  @doc """
  The edit tools `user` may call on `bench`: none unless they can write the workbench, then the kubernetes actions
  its default modes enable, its function tools, and its MCP servers' mutating tools.
  """
  @spec tools(Workbench.t, User.t) :: [struct]
  def tools(%Workbench{} = bench, %User{} = user) do
    case Policies.allow(bench, user, :write) do
      {:ok, _} ->
        %{tools: tools} = bench = Repo.preload(bench, [tools: [:cloud_connection, :mcp_server]])
        kube_tools(bench, user) ++ Tools.function_tools(tools || []) ++ proxied(tools || [])
      _ -> []
    end
  end

  @doc "Whether a tool is one of the edit tools, which only run once a human approves them."
  @spec edit?(term) :: boolean
  def edit?(%mod{}) when mod in @kube, do: true
  def edit?(%FunctionCall{}), do: true
  def edit?(%MCPTool{} = tool), do: not Proxied.readonly?(tool)
  def edit?(_), do: false

  @doc "The modules of the kubernetes edit tools."
  @spec kube_modules() :: [module]
  def kube_modules(), do: @kube

  @doc """
  Asks for a validated edit tool call: resolves what it would do, raises an approval for it with a human, and waits
  a while for the outcome.  Console runs the call once it's approved (see `Console.AI.Workbench.MCP.Approvals`), so
  a devbox call that stops waiting gets back a pending message, and the outcome goes to its thread later.

  A stateless (2026-07-28) client is asked through an input request instead, since it has no session to elicit on:
  with `:input` set, the first call raises the approval and returns `{:input_required, approval, summary}` for the
  server to ask with, and the client's retry, carrying `input: %{approval_id: id, response: answer}`, decides it and
  waits for the outcome.  A retry without an answer asks again.
  """
  @spec run(struct, ctx) :: {:ok, binary} | {:error, binary} | {:input_required, WorkbenchMcpApproval.t, binary}
  def run(tool, %{input: %{approval_id: id} = input} = ctx) when is_binary(id), do: resume(tool, id, input, ctx)
  def run(tool, %{input: %{}, workbench: bench, user: user, arguments: args} = ctx) do
    with {:ok, :approvable} <- resolve(tool),
         {:ok, approval} <- Approvals.create(approval_attrs(tool, args, ctx), bench, user) do
      {:input_required, approval, summary(tool)}
    else
      {:ok, message} when is_binary(message) -> {:ok, message}
      {:error, %Ecto.Changeset{} = cs} -> {:error, "couldn't request approval: #{inspect(cs.errors)}"}
      {:error, err} -> {:error, stringify(err)}
    end
  end
  def run(tool, %{workbench: bench, user: user, arguments: args} = ctx) do
    with {:ok, :approvable} <- resolve(tool),
         {:ok, approval} <- Approvals.create(approval_attrs(tool, args, ctx), bench, user) do
      Approvals.request(approval, summary(tool), ctx[:elicit])
      case Approvals.await_outcome(approval, window(approval), ctx[:on_output]) do
        {:pending, msg} -> {:ok, msg}
        res -> res
      end
    else
      # nothing to approve: the tool resolved to an answer, eg the cluster doesn't exist
      {:ok, message} when is_binary(message) -> {:ok, message}
      {:error, %Ecto.Changeset{} = cs} -> {:error, "couldn't request approval: #{inspect(cs.errors)}"}
      {:error, err} -> {:error, stringify(err)}
    end
  end

  # the client's retry: its answer decides the approval (unless it's been decided meanwhile), then the outcome is
  # awaited as for any other call.  no answer yet, and it's still pending: ask again
  defp resume(tool, id, input, %{user: user} = ctx) do
    case {input[:response], Approvals.get(id)} do
      {_, nil} -> {:error, "this approval no longer exists"}
      {nil, %WorkbenchMcpApproval{status: :pending} = approval} -> {:input_required, approval, summary(tool)}
      {response, _} ->
        with {:ok, approval} <- Approvals.input_reply(id, response || %{}, user) do
          case Approvals.await_outcome(approval, window(approval), ctx[:on_output]) do
            {:pending, msg} -> {:ok, msg}
            res -> res
          end
        end
    end
  end

  defp window(%WorkbenchMcpApproval{session_id: sid}) when is_binary(sid),
    do: Console.conf(:mcp_approval_window) || agent_window(sid)
  defp window(approval), do: Approvals.ttl(approval)

  @doc false
  def agent_window(session_id) do
    case Repo.get(DevboxInstanceSession, session_id) do
      %DevboxInstanceSession{agent: agent} -> Map.get(@agent_windows, agent, @devbox_window)
      _ -> @devbox_window
    end
  end

  defp approval_attrs(tool, args, ctx) do
    %{
      tool: Toolset.mcp_name(tool),
      arguments: args,
      explanation: Map.get(tool, :explanation),
      instance_id: ctx[:instance_id],
      session_id: ctx[:session_id],
      mcp_session_id: ctx[:mcp_session_id],
      workbench_tool_id: workbench_tool_id(tool)
    }
  end

  # a call is approved for the function or integration it named, not whatever has that name when it runs
  defp workbench_tool_id(%FunctionCall{tool: %{id: id}}), do: id
  defp workbench_tool_id(%MCPTool{tool: %{id: id}}), do: id
  defp workbench_tool_id(_), do: nil

  # implementing a tool only resolves it into a request, which is what the user approves; it runs nothing.  an mcp
  # tool has no such step, implementing it is the call itself
  defp resolve(%MCPTool{}), do: {:ok, :approvable}
  defp resolve(tool) do
    case Tool.implement(tool, tool) do
      {:ok, %KubeRequest{}} -> {:ok, :approvable}
      {:ok, %KubeDrain{}} -> {:ok, :approvable}
      {:ok, %KubeShell{}} -> {:ok, :approvable}
      {:ok, %FunctionCall{}} -> {:ok, :approvable}
      {:ok, message} when is_binary(message) -> {:ok, message}
      {:error, err} -> {:error, err}
      other -> {:error, "unexpected result from #{Tool.name(tool)}: #{inspect(other)}"}
    end
  end

  @doc """
  Runs an approved, validated edit tool as `user`, returning its output.  Supported options:

    * `:on_output` - `fun(chunk, seq)` called with a pod exec's output as it arrives
  """
  @spec perform(struct, User.t, keyword) :: {:ok, binary} | {:error, binary}
  def perform(tool, user, opts \\ [])
  def perform(%MCPTool{} = tool, %User{}, _) do
    case Tool.implement(tool, tool) do
      {:ok, output} -> {:ok, stringify(output)}
      {:error, err} -> {:error, stringify(err)}
    end
  end
  def perform(tool, %User{} = user, opts) do
    case Tool.implement(tool, tool) do
      {:ok, %KubeRequest{} = req} -> kube_request(req, user)
      {:ok, %KubeDrain{} = drain} -> kube_drain(drain, user)
      {:ok, %KubeShell{} = shell} -> kube_exec(shell, user, opts[:on_output])
      {:ok, %FunctionCall{tool: wt, input: input}} -> function_call(wt, input)
      {:ok, message} when is_binary(message) -> {:ok, message}
      {:error, err} -> {:error, stringify(err)}
      other -> {:error, "unexpected result from #{Tool.name(tool)}: #{inspect(other)}"}
    end
  end

  defp kube_request(%KubeRequest{} = req, user) do
    case KubeRequest.invoke(req, user) do
      {:ok, %{} = output} ->
        output
        |> KUtils.sanitize_kube_resource()
        |> KUtils.redact_secret()
        |> Jason.encode()
      {:ok, output} -> {:ok, stringify(output)}
      {:error, {:http_error, _, %{"message" => msg}}} -> {:error, "kubernetes request failed: #{msg}"}
      {:error, err} -> {:error, "kubernetes request failed: #{stringify(err)}"}
    end
  end

  defp kube_drain(%KubeDrain{node: node} = drain, user) do
    case KubeDrain.invoke(drain, user) do
      {:ok, _} -> {:ok, "Node #{node} drained successfully"}
      {:error, {:http_error, _, %{"message" => msg}}} -> {:error, "kubernetes node drain failed: #{msg}"}
      {:error, err} -> {:error, "kubernetes node drain failed: #{stringify(err)}"}
    end
  end

  defp kube_exec(%KubeShell{} = shell, user, on_output) do
    case KubeShell.invoke(shell, user, on_output: on_output) do
      {:ok, output} -> {:ok, output}
      {:error, err} -> {:error, "kubernetes exec failed: #{stringify(err)}"}
    end
  end

  defp function_call(wt, input) do
    case FunctionCall.call_function(wt, input) do
      {:ok, output} -> {:ok, stringify(output)}
      {:error, err} -> {:error, "function call failed: #{stringify(err)}"}
    end
  end

  defp proxied(tools), do: Proxied.tools(tools) |> Enum.filter(&edit?/1)

  defp kube_tools(%Workbench{modes: %{kubernetes: %{} = k8s} = modes}, %User{} = user) do
    # a stand-in job carrying the workbench's default modes, so the tools' namespace restrictions apply as they do
    # for a job started from it
    job = %WorkbenchJob{modes: modes, user: user}

    [
      {k8s.update, %KubeUpdate{job: job, user: user}},
      {k8s.delete, %KubeDelete{job: job, user: user}},
      {k8s.exec, %KubeExec{job: job, user: user}},
      {k8s.drain, %KubeDrainTool{job: job, user: user}}
    ]
    |> Enum.filter(fn {enabled, _} -> enabled end)
    |> Enum.map(&elem(&1, 1))
  end
  defp kube_tools(_, _), do: []

  # what the user is approving, from the validated input rather than anything the box said about it
  defp summary(%KubeUpdate{} = t),
    do: lines(["#{t.operation} #{t.kind} #{ns(t.namespace)}#{t.name} on cluster #{t.cluster}", "```json\n#{t.json}\n```", reason(t)])
  defp summary(%KubeDelete{} = t),
    do: lines(["delete #{t.kind} #{ns(t.namespace)}#{t.name} on cluster #{t.cluster}", reason(t)])
  defp summary(%KubeExec{} = t),
    do: lines(["exec in #{t.namespace}/#{t.pod} (container #{t.container}) on cluster #{t.cluster}:", "```\n#{t.command}\n```", reason(t)])
  defp summary(%KubeDrainTool{} = t),
    do: lines(["cordon and drain node #{t.node} on cluster #{t.cluster}", reason(t)])
  defp summary(%FunctionCall{tool: wt, input: input} = t),
    do: lines(["call function #{wt.name} with input:", "```json\n#{Jason.encode!(input, pretty: true)}\n```", reason(t)])

  defp summary(%MCPTool{tool: wt, mcp_tool: %{name: name}, input: input}),
    do: lines(["call #{name} on #{wt.name} (#{wt.tool}) with input:", "```json\n#{Jason.encode!(input, pretty: true)}\n```"])

  defp ns(ns) when is_binary(ns) and byte_size(ns) > 0, do: "#{ns}/"
  defp ns(_), do: ""

  defp reason(%{explanation: e}) when is_binary(e) and byte_size(e) > 0, do: "Reason: #{e}"
  defp reason(_), do: nil

  defp lines(lines), do: Enum.reject(lines, &is_nil/1) |> Enum.join("\n\n")

  defp stringify(s) when is_binary(s), do: s
  defp stringify(s) do
    case Console.Middleware.ErrorHandler.message(s) do
      msg when is_binary(msg) -> msg
      msg when is_atom(msg) -> Atom.to_string(msg)
      _ -> inspect(s)
    end
  end
end
