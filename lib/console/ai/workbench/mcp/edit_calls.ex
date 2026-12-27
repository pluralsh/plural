defmodule Console.AI.Workbench.MCP.EditCalls do
  @moduledoc """
  Runs a workbench edit tool call outside its MCP session's request slot.

  Anubis serves a session's requests one at a time: a request is only dispatched once the one before it has replied.
  An edit tool call waits on a human to approve it (minutes) and then on console running it (a pod exec, up to half an
  hour), so while one waited every other call the client made on the session queued behind it, read-only ones too, and a
  call the client had already given up on kept the slot until its approval window ran out.

  `ConsoleWeb.Plugs.WorkbenchMCP` hands edit tool calls here instead.  The call runs under the request's own process,
  with the session's frame (fetched from the session, see `Console.AI.Workbench.MCP.Server.handle_call/3`) and this
  request's assigns and `_meta`, so the session goes on serving other requests meanwhile.  Everything else about the
  call is as it was: the same handler, progress notifications through the session, approvals raised the same way.

  A client's `notifications/cancelled` for such a call can land on any node, so it's broadcast (see `cancel/3`), and
  stops the call the way anubis stops one it runs.
  """
  require Logger
  alias Anubis.MCP.{Error, Message}
  alias Anubis.Server.Frame
  alias Console.AI.Workbench.MCP.Server

  @frame_timeout :timer.seconds(5)

  @doc "The frame of a live session, or `:error` if there's no such session (anubis then answers the request itself)."
  @spec frame(binary) :: {:ok, Frame.t} | :error
  def frame(session_id) when is_binary(session_id) do
    %{registry_mod: registry} = Anubis.Server.Supervisor.get_session_config(Server)
    with {:ok, pid} <- registry.lookup_session(Anubis.Server.Registry.registry_name(Server), session_id),
         {:ok, %Frame{} = frame} <- GenServer.call(pid, :workbench_frame, @frame_timeout) do
      {:ok, frame}
    else
      _ -> :error
    end
  catch
    :exit, _ -> :error
  end
  def frame(_), do: :error

  @doc "A session's frame as anubis would build it for `request` arriving on `conn`."
  @spec for_request(Frame.t, Plug.Conn.t, map) :: Frame.t
  def for_request(%Frame{context: context} = frame, %Plug.Conn{} = conn, request) do
    frame = Frame.assign(frame, conn.assigns)
    Frame.put_request_meta(%{frame | context: %{context | headers: Map.new(conn.req_headers)}}, request)
  end

  @doc """
  Runs a `tools/call` request with `frame`, returning its encoded JSON-RPC reply.  A cancellation of the request stops
  it, replying as anubis does to a cancelled request.
  """
  @spec run(map, Frame.t) :: binary
  def run(%{"id" => id} = request, %Frame{context: %{session_id: session_id, session_pid: session}} = frame) do
    topic = topic(session_id, id)
    :ok = Phoenix.PubSub.subscribe(Console.PubSub, topic)
    task = Task.Supervisor.async_nolink(Console.AI.TaskSupervisor, fn ->
      if is_pid(session), do: Anubis.Server.put_session(session)
      Server.handle_request(request, frame)
    end)

    try do
      await(task, id)
    after
      Phoenix.PubSub.unsubscribe(Console.PubSub, topic)
    end
    |> JSON.encode!()
  end

  @doc "Stops the edit tool call `request_id` of `session_id`, wherever it's running."
  @spec cancel(binary, term, term) :: :ok
  def cancel(session_id, request_id, reason) when is_binary(session_id),
    do: Phoenix.PubSub.broadcast(Console.PubSub, topic(session_id, request_id), {:workbench_mcp_cancelled, reason})
  def cancel(_, _, _), do: :ok

  defp await(%Task{ref: ref} = task, id) do
    receive do
      {^ref, result} ->
        Process.demonitor(ref, [:flush])
        reply(result, id)
      {:DOWN, ^ref, :process, _, reason} ->
        Logger.error("workbench mcp edit call #{inspect(id)} crashed: #{inspect(reason)}")
        Error.build_json_rpc(Error.protocol(:internal_error, %{message: "Tool execution crashed"}), id)
      {:workbench_mcp_cancelled, reason} ->
        Task.shutdown(task, :brutal_kill)
        Error.build_json_rpc(Error.execution("Request cancelled", %{reason: reason}), id)
    end
  end

  defp reply({:reply, response, _}, id), do: Message.build_response(response, id)
  defp reply({:error, %Error{} = error, _}, id), do: Error.build_json_rpc(error, id)
  defp reply(other, id) do
    Logger.error("workbench mcp edit call #{inspect(id)} returned #{inspect(other)}")
    Error.build_json_rpc(Error.protocol(:internal_error, %{message: "Invalid handler return value"}), id)
  end

  defp topic(session_id, request_id), do: "workbench_mcp_call:#{session_id}:#{inspect(request_id)}"
end
