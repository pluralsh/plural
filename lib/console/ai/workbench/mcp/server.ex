defmodule Console.AI.Workbench.MCP.Server do
  @moduledoc """
  Exposes a workbench's toolset as an MCP server, so the tools configured on a workbench can
  be driven by any external agent.

  The workbench and acting user are bound by `ConsoleWeb.Plugs.WorkbenchMCP`, which authorizes
  the request before it ever reaches this module.  Tools are registered per session from that
  workbench and dispatched back through the standard `Console.AI.Tool` contract.

  Users who can write the workbench also get the edit tools in `Console.AI.Workbench.MCP.Edits` (kubernetes actions
  and function tools) when there's a way to ask them for approval: a devbox thread, which gets a console-owned
  interaction, or, for any other client, the `elicitation` capability.  Console runs an approved call itself; see
  `Console.AI.Workbench.MCP.Approvals`.  A pod exec streams its output back as progress notifications while the call
  waits, when it carries a progress token.
  """
  use Anubis.Server,
    name: "plural-workbench",
    version: "0.1.0",
    capabilities: [:tools]

  alias Anubis.MCP.Error
  alias Anubis.Server.{Frame, Handlers, InputRequired, Notifier, Registry, Response}
  alias Anubis.Server.Transport.StreamableHTTP
  alias Anubis.Server.Component.Tool, as: MCPTool
  alias Console.AI.Tool
  alias Console.AI.Workbench.Environment
  alias Console.Middleware.ErrorHandler
  alias Console.AI.Workbench.MCP.{AgentRunTool, Approvals, Edits, Toolset}
  alias Console.AI.Workbench.MCP.Toolset.Classify
  alias Console.Schema.{AgentRuntime, User, Workbench}

  # the key a stateless client answers an approval's input request under
  @approval_input "approve"

  @impl true
  def init(_client_info, %Frame{assigns: %{mcp: %{workbench: %Workbench{} = bench, user: %User{} = user} = mcp}} = frame) do
    Toolset.tools(bench, user, edits: approvable?(mcp, frame))
    |> Enum.concat(AgentRunTool.tools(mcp))
    |> Toolset.filter(mcp[:filter] || :all)
    |> Toolset.mcp_index()
    |> bind(frame, bench, user)
  end
  def init(_, _), do: {:error, "no workbench is bound to this session"}

  # tools/list and other methods never reach handle_tool_call/3, so the binding has to
  # be checked on the way in.  handle_tool_call/3 checks again because builtin tools
  # authorize against the user captured at init, not the caller of the current request.
  @impl true
  def handle_request(request, %Frame{assigns: assigns} = frame) do
    with :ok <- verify_binding(assigns),
         :ok <- indexed(assigns) do
      Handlers.handle(request, __MODULE__, frame)
    else
      {:error, message} -> {:error, Error.execution(error_message(message)), frame}
    end
  end

  @impl true
  def handle_tool_call(name, args, %Frame{assigns: assigns} = frame) do
    with :ok <- verify_binding(assigns),
         :ok <- indexed(assigns),
         {:ok, tool} <- fetch_tool(assigns, name),
         :ok <- put_context(assigns),
         {:ok, tool} <- Tool.policy(tool, args, policies(assigns)),
         {:ok, validated} <- Tool.validate(tool, args) do
      call(validated, args, assigns, frame)
      |> respond(assigns, frame)
    else
      {:error, %Ecto.Changeset{} = cs} ->
        {:error, Error.protocol(:invalid_params, %{message: changeset_message(cs)}), frame}
      {:error, :not_found} ->
        {:error, Error.protocol(:invalid_params, %{message: "tool not found: #{name}"}), frame}
      {:error, message} ->
        {:error, Error.execution(error_message(message)), frame}
    end
  end

  # the session's frame, for an edit tool call run outside the session's request slot (see EditCalls).  anubis serves
  # this while a request is in flight, since it isn't one
  @impl true
  def handle_call(:workbench_frame, _from, frame), do: {:reply, {:ok, frame}, frame}
  def handle_call(_, _from, frame), do: {:reply, {:error, :unknown_call}, frame}

  @doc """
  Whether `name` is an edit tool this session can call, which `ConsoleWeb.Plugs.WorkbenchMCP` runs outside the
  session's request slot (see `Console.AI.Workbench.MCP.EditCalls`): it waits on a human, and then on the run.
  """
  @spec edit_call?(binary, Frame.t) :: boolean
  def edit_call?(name, %Frame{assigns: assigns}) when is_binary(name) do
    with :ok <- verify_binding(assigns),
         :ok <- indexed(assigns),
         {:ok, tool} <- fetch_tool(assigns, name) do
      Edits.edit?(tool)
    else
      _ -> false
    end
  end
  def edit_call?(_, _), do: false

  # a devbox thread can always be asked, through console's own interaction.  any other caller needs to elicit, and a
  # devbox without a thread can't be asked at all: its elicitation replies would come from the agent
  defp approvable?(%{session_id: sid}, _) when is_binary(sid), do: true
  defp approvable?(%{instance_id: iid}, _) when is_binary(iid), do: false
  defp approvable?(_, frame), do: Frame.client_supports?(frame, "elicitation")

  defp call(tool, args, %{mcp: %{workbench: bench, user: user} = mcp}, frame) do
    case Edits.edit?(tool) do
      true ->
        with {:ok, input} <- input(mcp, frame) do
          Edits.run(tool, %{
            workbench: bench,
            user: user,
            arguments: args,
            instance_id: mcp[:instance_id],
            session_id: mcp[:session_id],
            # a stateless request's session is its own, gone once it answers: its approval belongs to no session
            mcp_session_id: if(input, do: nil, else: frame.context.session_id),
            elicit: &elicit(frame, &1, &2, &3),
            on_output: progress(frame),
            input: input
          })
        end
      false -> Tool.implement(tool, tool)
    end
  end

  # a stateless (2026-07-28) client has no session to elicit on, so it's asked for approval with an input request, and
  # its retry carries the answer and the (signed) state naming the approval.  anubis signs no principal for us, since
  # the plug authenticates, so the state carries the user and workbench and they must match the retry's.  devbox calls
  # go through their thread's interaction whatever the era
  defp input(%{session_id: sid}, _) when is_binary(sid), do: {:ok, nil}
  defp input(%{instance_id: iid}, _) when is_binary(iid), do: {:ok, nil}
  defp input(%{workbench: %Workbench{id: bench_id}, user: %User{id: user_id}}, %Frame{} = frame) do
    case {stateless?(frame), Frame.request_state(frame)} do
      {false, _} -> {:ok, nil}
      {true, nil} -> {:ok, %{}}
      {true, %{approval: id, user: ^user_id, workbench: ^bench_id}} ->
        {:ok, %{approval_id: id, response: Frame.input_response(frame, @approval_input)}}
      {true, _} -> {:error, "this approval was asked for someone else"}
    end
  end

  defp stateless?(%Frame{context: %{protocol_version: v}}) when is_binary(v),
    do: Anubis.Protocol.Registry.era(v) == {:ok, :stateless}
  defp stateless?(_), do: false

  # sent by hand rather than through anubis, which would hold the reply until this call returns: the reply comes back
  # under our own id, and ConsoleWeb.Plugs.WorkbenchMCP routes it to the approval
  defp elicit(%Frame{context: %{session_id: session_id}}, approval, message, schema) when is_binary(session_id) do
    %{
      "jsonrpc" => "2.0",
      "id" => Approvals.elicitation_id(approval),
      "method" => "elicitation/create",
      "params" => %{"message" => message, "requestedSchema" => schema}
    }
    |> Jason.encode!()
    |> then(&StreamableHTTP.route_to_session(Registry.transport_name(__MODULE__, :streamable_http), session_id, &1))
    |> case do
      :ok -> :ok
      {:ok, _} -> :ok
      err -> err
    end
  end
  defp elicit(_, _, _, _), do: {:error, "no session to send an elicitation to"}

  defp progress(frame) do
    case Frame.progress_token(frame) do
      nil -> nil
      # heartbeats and a run's output share the call's progress, which must only increase: it's counted here, in the
      # process handling the call, rather than taken from the output's own sequence
      token -> fn chunk, _seq ->
        n = Process.get({:mcp_progress, token}, 0) + 1
        Process.put({:mcp_progress, token}, n)
        Notifier.progress(frame, token, n, message: chunk)
      end
    end
  end

  # tool failures come back as isError tool results rather than protocol errors, so the
  # calling model can see what went wrong and adapt
  defp respond({:input_required, approval, summary}, %{mcp: %{workbench: %Workbench{id: bench_id}, user: %User{id: user_id}}}, frame) do
    {message, schema} = Approvals.elicitation(approval, summary)
    input =
      InputRequired.new()
      |> InputRequired.elicit(@approval_input, message, schema)
      |> InputRequired.state(%{approval: approval.id, user: user_id, workbench: bench_id})
    {:reply, input, frame}
  end
  defp respond({:ok, result}, _, frame), do: {:reply, Response.text(Response.tool(), stringify(result)), frame}
  defp respond({:error, error}, _, frame), do: {:reply, Response.error(Response.tool(), error_message(error)), frame}
  defp respond(result, _, frame), do: {:reply, Response.text(Response.tool(), stringify(result)), frame}

  # session ids aren't scoped to a url or a user.  the plug re-authenticates and
  # re-resolves the workbench on every request, so a second reader of the same
  # workbench could replay the session and inherit the initializer's baked-in
  # tool permissions.  both identities have to match what init/2 bound.
  defp verify_binding(%{
    bound_workbench_id: workbench_id,
    bound_user_id: user_id,
    bound_thread: thread,
    mcp: %{workbench: %Workbench{id: workbench_id}, user: %User{id: user_id}} = mcp
  }) when is_binary(workbench_id) and is_binary(user_id) do
    case {mcp[:instance_id], mcp[:session_id]} do
      ^thread -> :ok
      _ -> {:error, "this MCP session belongs to a different devbox thread"}
    end
  end
  defp verify_binding(_), do: {:error, "this session is not bound to the requested workbench or user"}

  # anubis match-errors a failed init/2 on notifications/initialized, so a colliding
  # toolset is recorded on the frame and surfaced on the next real request instead
  defp indexed(%{mcp_index_error: message}) when is_binary(message), do: {:error, message}
  defp indexed(_), do: :ok

  defp bind({:ok, tools}, frame, bench, user) do
    Enum.reduce(tools, frame, fn {name, tool}, frame -> register(frame, name, tool) end)
    |> bound(bench, user)
    |> Frame.assign(:bound_tools, tools)
    |> then(& {:ok, &1})
  end
  defp bind({:error, message}, frame, bench, user) do
    bound(frame, bench, user)
    |> Frame.assign(:bound_tools, %{})
    |> Frame.assign(:mcp_index_error, message)
    |> then(& {:ok, &1})
  end

  defp bound(frame, %Workbench{id: workbench_id}, %User{id: user_id}) do
    frame
    |> Frame.assign(:bound_workbench_id, workbench_id)
    |> Frame.assign(:bound_user_id, user_id)
    |> Frame.assign(:bound_thread, {frame.assigns.mcp[:instance_id], frame.assigns.mcp[:session_id]})
  end

  defp fetch_tool(%{bound_tools: %{} = tools}, name) do
    case Map.fetch(tools, name) do
      {:ok, tool} -> {:ok, tool}
      :error -> {:error, :not_found}
    end
  end
  defp fetch_tool(_, _), do: {:error, :not_found}

  # same contract as Console.AI.Workbench.Toolchain: context first so Tool.actor/0
  # is set, then Tool.policy/3 against the workbench's compiled admission policies
  defp policies(%{mcp: %{workbench: bench}}), do: Environment.policies(bench)
  defp policies(_), do: []

  # tool context is process local and requests are dispatched in their own tasks, so this has
  # to happen here rather than in init/2
  defp put_context(%{mcp: %{user: %User{} = user, workbench: %Workbench{agent_runtime: %AgentRuntime{} = runtime}}}) do
    Tool.context(user: user, runtime: runtime)
    :ok
  end
  defp put_context(%{mcp: %{user: %User{} = user}}) do
    Tool.context(user: user)
    :ok
  end
  defp put_context(_), do: {:error, "no user is bound to this session"}

  # anubis treats :input_schema as a peri schema and runs it through Peri.to_json_schema/2,
  # which mangles the json schema our tools already emit, so the component is built directly.
  # a nil validator would make anubis drop the arguments, and validation is the changeset's job
  # anyway, so input validation is a passthrough here.
  defp register(%Frame{} = frame, name, tool) do
    mcp = %MCPTool{
      name: name,
      title: name,
      description: Tool.description(tool),
      input_schema: input_schema(tool),
      annotations: annotations(tool),
      validate_input: &{:ok, &1}
    }

    %{frame | tools: Map.put(frame.tools, name, mcp)}
  end

  defp annotations(%AgentRunTool{operation: "fetchAgentRunTodos"}), do: %{"readOnlyHint" => true}
  defp annotations(tool) do
    case Edits.edit?(tool) do
      true -> %{"readOnlyHint" => false, "destructiveHint" => true}
      false -> %{"readOnlyHint" => Classify.readonly?(tool)}
    end
  end

  defp input_schema(tool) do
    case Tool.json_schema(tool) do
      %{} = schema -> schema
      _ -> %{"type" => "object"}
    end
  end

  # Tools that persist a structured result for the UI (the observability tools' logs, series and traces) return it
  # beside `content`, the text meant for the model, which is all an MCP caller should get, as the chat engines do.
  # Any other structured result goes out as JSON rather than an Elixir term.
  defp stringify(%{content: content}) when is_binary(content), do: content
  defp stringify(result) when is_binary(result), do: result
  defp stringify(result) do
    case Jason.encode(result) do
      {:ok, json} -> json
      _ -> inspect(result)
    end
  rescue
    # some encoders raise rather than return an error, eg tentacat's for tuples
    _ -> inspect(result)
  end

  # errors read as they do over graphql: {:http_error, 404, %{"message" => ...}} is its message, changesets their
  # field errors, exceptions their message, rather than a term (which Jason can't encode)
  defp error_message(error) do
    case ErrorHandler.message(error) do
      msg when is_binary(msg) -> msg
      msg when is_atom(msg) -> Atom.to_string(msg)
      %{message: msg} when is_binary(msg) -> msg
      other -> stringify(other)
    end
  end

  defp changeset_message(%Ecto.Changeset{} = cs) do
    Ecto.Changeset.traverse_errors(cs, fn {msg, opts} ->
      Enum.reduce(opts, msg, fn {k, v}, acc -> String.replace(acc, "%{#{k}}", to_string(v)) end)
    end)
    |> inspect()
  end
end
