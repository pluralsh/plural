defmodule ConsoleWeb.Plugs.WorkbenchMCP do
  @moduledoc """
  Resolves the workbench addressed by the request path, enforces read access for the
  authenticated user, then hands off to the anubis streamable http transport.

  Two things are handled here rather than in anubis: the devbox thread a devbox caller names with `X-Devbox-Thread`
  (checked against its own instance), which edit tool approvals are raised on, and replies to the elicitations
  console sends for approvals, which anubis would hold until the waiting tool call returned
  (see `Console.AI.Workbench.MCP.Approvals`).

  Mounted behind a static forward prefix, so `path_info` is the remainder of the path.  The workbench is addressed
  in one of three ways:

    * `agent-runs/<run-id>`: the workbench of an agent run's workbench job, for that run's own user, and only while
      the run is live.
    * `devboxes/<instance-id>`: a devbox instance's workbench, for that instance's own token, which only verifies while
      the instance is live.
    * `<workbench-id>`: any workbench the caller can read.

  The `ext: true` mount, on the agent-facing host, only serves the scoped forms, so a leaked or long-lived user token
  can't reach arbitrary workbenches through it.  It keeps the bare form for devbox instance tokens, which are scoped
  to their instance and its workbench already, because older devbox gateways still build that url.
  """
  @behaviour Plug
  import Plug.Conn
  alias Anubis.Server.Transport.StreamableHTTP
  alias Console.AI.Workbench.MCP.Server
  alias Console.Deployments.{Agents, Policies, Workbenches}
  alias Console.Repo
  alias Console.AI.Workbench.MCP.{Approvals, EditCalls}
  import Console.Schema.AgentRun, only: [is_terminal: 1]
  alias Console.Schema.{AgentRun, DevboxInstance, DevboxInstanceSession, User, Workbench, WorkbenchTool}

  # an elicited edit tool call holds its request open while the user approves it (up to 10 minutes) and then while
  # console runs it, and a pod exec can run for up to 30 minutes on top of that.  devbox calls stop waiting long before
  @request_timeout :timer.minutes(45)

  @doc false
  def request_timeout(), do: @request_timeout

  @impl Plug
  def init(opts) do
    {ext, opts} = Keyword.pop(opts, :ext, false)
    transport =
      opts
      |> Keyword.put_new(:server, Server)
      |> Keyword.put_new(:request_timeout, @request_timeout)
      |> StreamableHTTP.Plug.init()
    %{ext: ext, transport: transport}
  end

  @impl Plug
  def call(%Plug.Conn{} = conn, %{transport: transport} = opts) do
    conn = fetch_query_params(conn)

    with {:user, %User{} = user} <- {:user, Guardian.Plug.current_resource(conn)},
         {:served, true} <- {:served, served?(conn, opts)},
         {:bench, {:ok, %Workbench{} = bench}} <- {:bench, resolve(conn, user)},
         {:devbox, true} <- {:devbox, devbox_allowed?(conn, bench)},
         {:filter, {:ok, filter}} <- {:filter, filter(conn.query_params)},
         {:allow, {:ok, %Workbench{} = bench}} <- {:allow, Policies.allow(bench, user, :read)},
         {:thread, {:ok, session_id}} <- {:thread, thread(conn)} do
      conn
      |> assign(:mcp, %{
        user: user,
        workbench: Repo.preload(bench, [:agent_runtime]),
        filter: filter,
        instance_id: instance_id(conn),
        session_id: session_id
      })
      |> dispatch(user, transport)
    else
      {:user, _} -> deny(conn, 401, "unauthenticated")
      {:served, _} -> deny(conn, 403, "this host only serves a live agent run's or devbox's workbench, under agent-runs/<id> or devboxes/<id>")
      {:bench, {:error, status, msg}} -> deny(conn, status, msg)
      {:devbox, _} -> deny(conn, 403, "devbox instances can only reach their own workbench")
      {:filter, _} -> deny(conn, 400, "unknown tool category in the categories filter")
      {:allow, _} -> deny(conn, 403, "you do not have read access to this workbench")
      {:thread, _} -> deny(conn, 403, "devbox thread not found on this instance")
    end
  end

  # the agent host only serves the scoped forms, and the bare one to devbox tokens, which older gateways still send
  defp served?(%Plug.Conn{path_info: [_], assigns: assigns}, %{ext: true}), do: is_map_key(assigns, :devbox_instance)
  defp served?(_, _), do: true

  # the workbench a request addresses, see the moduledoc for the forms
  defp resolve(%Plug.Conn{path_info: ["agent-runs", id]}, user), do: run_workbench(id, user)
  defp resolve(%Plug.Conn{path_info: ["devboxes", id], assigns: %{devbox_instance: %DevboxInstance{id: id} = inst}}, _),
    do: found(inst)
  defp resolve(%Plug.Conn{path_info: ["devboxes", _]}, _),
    do: {:error, 403, "only a devbox instance's own token can reach its workbench"}
  defp resolve(%Plug.Conn{path_info: [id]}, _), do: found(workbench(id))
  defp resolve(_, _), do: found(nil)

  defp run_workbench(id, %User{id: user_id}) do
    case agent_run(id) do
      %AgentRun{user_id: uid} when uid != user_id -> {:error, 403, "only the agent run's own user can reach its workbench"}
      %AgentRun{status: s} when is_terminal(s) -> {:error, 410, "agent run has finished"}
      %AgentRun{} = run -> found(Repo.preload(run, workbench_job: :workbench).workbench_job)
      _ -> found(nil)
    end
  end

  # a workbench, or what holds one (a devbox instance, an agent run's workbench job)
  defp found(%Workbench{} = bench), do: {:ok, bench}
  defp found(%{workbench: %Workbench{} = bench}), do: {:ok, bench}
  defp found(_), do: {:error, 404, "workbench not found"}

  defp devbox_allowed?(%Plug.Conn{assigns: %{devbox_instance: %{workbench_id: id}}}, %Workbench{id: id}), do: true
  defp devbox_allowed?(%Plug.Conn{assigns: %{devbox_instance: _}}, _), do: false
  defp devbox_allowed?(_, _), do: true

  defp instance_id(%Plug.Conn{assigns: %{devbox_instance: %{id: id}}}), do: id
  defp instance_id(_), do: nil

  # an edit tool call waits on a human and then on its run, so it runs here rather than in the session's one request
  # slot, which would hold every other call on the session behind it (see EditCalls)
  defp dispatch(%Plug.Conn{method: "POST", body_params: %{"method" => "tools/call", "id" => _, "params" => %{"name" => name} = params} = body} = conn, _, opts)
       when not is_map_key(params, "task") do
    session_id = session_id(conn, opts)
    with {:ok, frame} <- EditCalls.frame(session_id),
         frame = EditCalls.for_request(frame, conn, body),
         true <- Server.edit_call?(name, frame) do
      send_reply(conn, EditCalls.run(body, frame), session_id, opts)
    else
      _ -> StreamableHTTP.Plug.call(conn, opts)
    end
  end
  # a cancellation stops an edit tool call running outside anubis, on whichever node it is; anubis still hears of it
  defp dispatch(%Plug.Conn{method: "POST", body_params: %{"method" => "notifications/cancelled", "params" => %{"requestId" => id} = params}} = conn, _, opts) do
    EditCalls.cancel(session_id(conn, opts), id, Map.get(params, "reason", "cancelled"))
    StreamableHTTP.Plug.call(conn, opts)
  end
  # replies to our own elicitations go to their approval; everything else is anubis's
  defp dispatch(%Plug.Conn{method: "POST", body_params: %{"id" => rpc_id} = body} = conn, user, opts)
       when not is_map_key(body, "method") do
    case Approvals.from_elicitation_id(rpc_id) do
      nil -> StreamableHTTP.Plug.call(conn, opts)
      approval_id -> elicitation_reply(conn, approval_id, body, user)
    end
  end
  defp dispatch(conn, _, opts), do: StreamableHTTP.Plug.call(conn, opts)

  defp session_id(conn, %{session_header: header}), do: conn |> get_req_header(header) |> List.first()

  # as anubis replies: over sse when the client takes it, otherwise as json
  defp send_reply(conn, reply, session_id, %{session_header: header}) do
    conn = put_resp_header(conn, header, session_id)
    case conn |> get_req_header("accept") |> Enum.any?(&String.contains?(&1, "text/event-stream")) do
      true ->
        conn = Anubis.SSE.Streaming.prepare_connection(conn)
        case Anubis.SSE.Streaming.send_event(conn, reply, nil) do
          {:ok, conn} -> conn
          {:error, _} -> conn
        end
      false ->
        conn
        |> put_resp_content_type("application/json")
        |> send_resp(200, reply)
    end
  end

  # a devbox's replies would come from its agent, so they never count
  defp elicitation_reply(%Plug.Conn{assigns: %{devbox_instance: _}} = conn, _, _, _),
    do: deny(conn, 403, "devbox instances can't answer approvals")
  defp elicitation_reply(conn, approval_id, body, user) do
    session = conn |> get_req_header("mcp-session-id") |> List.first()
    case Approvals.elicitation_reply(approval_id, body, user, session) do
      {:ok, _} -> send_resp(conn, 202, "")
      {:error, msg} -> deny(conn, 409, inspect_error(msg))
    end
  end

  defp inspect_error(msg) when is_binary(msg), do: msg
  defp inspect_error(msg), do: inspect(msg)

  # the thread a devbox caller is working in, which must be one of its own instance's
  # (imported sessions have no console thread, and send the header empty)
  defp thread(%Plug.Conn{assigns: %{devbox_instance: %{id: inst_id}}} = conn) do
    case conn |> get_req_header("x-devbox-thread") |> Enum.map(&String.trim/1) do
      [tid | _] when tid != "" ->
        with {:ok, tid} <- Ecto.UUID.cast(tid),
             %DevboxInstanceSession{instance_id: ^inst_id, id: id} <- Repo.get(DevboxInstanceSession, tid) do
          {:ok, id}
        else
          _ -> :error
        end
      _ -> {:ok, nil}
    end
  end
  defp thread(_), do: {:ok, nil}

  defp workbench(id) do
    with {:ok, id} <- Ecto.UUID.cast(id),
      do: Workbenches.get_workbench(id)
  end

  defp agent_run(id) do
    with {:ok, id} <- Ecto.UUID.cast(id),
      do: Agents.get_agent_run(id)
  end

  defp filter(%{"tools" => tools}), do: {:ok, {:names, split(tools)}}
  defp filter(%{"categories" => categories}) do
    with {:ok, categories} <- cast_categories(split(categories)),
      do: {:ok, {:categories, categories}}
  end
  defp filter(_), do: {:ok, :all}

  defp cast_categories(values) do
    Enum.reduce_while(values, {:ok, []}, fn value, {:ok, acc} ->
      case Ecto.Type.cast(WorkbenchTool.Category, value) do
        {:ok, category} -> {:cont, {:ok, [category | acc]}}
        _ -> {:halt, :error}
      end
    end)
  end

  defp split(value), do: String.split(value, ",", trim: true)

  defp deny(conn, status, message) do
    conn
    |> put_resp_content_type("application/json")
    |> send_resp(status, Jason.encode!(%{error: message}))
    |> halt()
  end
end
