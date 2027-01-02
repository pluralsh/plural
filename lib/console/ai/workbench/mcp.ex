defmodule Console.AI.Workbench.MCP do
  alias Anubis.MCP.Error
  alias Console.AI.MCP.Tool
  alias Console.AI.Tools.Workbench.MCP, as: MCPTool
  alias Console.AI.Workbench.MCP.{Basic, Linear, Atlassian, Exa, Github, Clients}
  alias Console.Schema.{WorkbenchTool, WorkbenchJob}

  @ready_timeout :timer.seconds(10)

  @callback transport(%WorkbenchTool{}) :: {:streamable_http, list}

  def mcp?(%WorkbenchTool{tool: :mcp}), do: true
  def mcp?(%WorkbenchTool{tool: :linear}), do: true
  def mcp?(%WorkbenchTool{tool: :atlassian}), do: true
  def mcp?(%WorkbenchTool{tool: :exa}), do: true
  def mcp?(%WorkbenchTool{tool: :github}), do: false
  def mcp?(_), do: false

  def transport(%WorkbenchTool{tool: :mcp} = t), do: Basic.transport(t)
  def transport(%WorkbenchTool{tool: :linear} = t), do: Linear.transport(t)
  def transport(%WorkbenchTool{tool: :atlassian} = t), do: Atlassian.transport(t)
  def transport(%WorkbenchTool{tool: :exa} = t), do: Exa.transport(t)
  def transport(%WorkbenchTool{tool: :github} = t), do: Github.transport(t)

  @doc "Makes sure a client is running for every MCP-backed tool, reusing any already up."
  @spec start_clients([WorkbenchTool.t] | map) :: {:ok, [pid]} | Console.error
  def start_clients(%{} = tools), do: start_clients(Map.values(tools))
  def start_clients(tools) when is_list(tools) do
    Enum.filter(tools, &mcp?/1)
    |> Enum.reduce_while({:ok, []}, fn tool, {:ok, pids} ->
      case Clients.ensure_started(tool) do
        {:ok, pid} -> {:cont, {:ok, [pid | pids]}}
        err -> {:halt, err}
      end
    end)
  end

  @doc "Starts a tool's client in the background, or keeps a running one from idling out, ahead of calls to it."
  @spec warm(WorkbenchTool.t) :: :ok
  def warm(%WorkbenchTool{} = tool) do
    Task.Supervisor.start_child(Console.AI.TaskSupervisor, fn -> Clients.ensure_started(tool) end)
    :ok
  end

  def expand_tools(%{} = tools, job), do: expand_tools(Map.values(tools), job)
  def expand_tools(tools, %WorkbenchJob{} = j) when is_list(tools) do
    Enum.filter(tools, &mcp?/1)
    |> Enum.flat_map(fn tool ->
      case list_tools(tool) do
        {:ok, mcp_tools} ->
          Enum.flat_map(mcp_tools, fn
            %Tool{} = mcp_tool -> [%MCPTool{tool: tool, mcp_tool: mcp_tool, job: j}]
            _ -> []
          end)
        _ -> []
      end
    end)
  end

  def list_tools(%WorkbenchTool{} = t) do
    Console.Retrier.retry(fn -> call(t, &Anubis.Client.list_tools/1) end, max: 3, pause: 150)
    |> case do
      {:ok, %Anubis.MCP.Response{result: %{"tools" => found}}} when is_list(found) ->
        {:ok, Enum.flat_map(found, fn
          tool when is_map(tool) -> List.wrap(Tool.new(tool))
          _ -> []
        end)}
      err -> {:error, "failed to list tools: #{describe(err)}"}
    end
  end

  def invoke(%WorkbenchTool{} = t, name, args) do
    call(t, &Anubis.Client.call_tool(&1, name, args))
    |> case do
      {:ok, %Anubis.MCP.Response{result: %{"content" => content}}} ->
        {:ok, concat_content(content)}
      {:error, error} -> {:error, "MCP Server tool #{name} for #{t.name} has error: #{describe(error)}"}
    end
  end

  @doc """
  Invokes a tool that declares an output schema, returning its structured content as json.  Servers that only send text
  are left as is, since the spec has them serialize the same json there too.
  """
  def invoke_structured(%WorkbenchTool{} = t, name, args) do
    case call(t, &Anubis.Client.call_tool(&1, name, args)) do
      {:ok, %Anubis.MCP.Response{result: %{"isError" => true} = result}} ->
        {:error, "MCP Server tool #{name} for #{t.name} has error: #{concat_content(result["content"] || [])}"}
      {:ok, %Anubis.MCP.Response{result: %{"structuredContent" => %{} = content}}} -> Jason.encode(content)
      {:ok, %Anubis.MCP.Response{result: %{"content" => content}}} -> {:ok, concat_content(content)}
      {:error, error} -> {:error, "MCP Server tool #{name} for #{t.name} has error: #{describe(error)}"}
    end
  end

  # a rejected request's error carries the server's url, and some servers (Exa) take their api key in its query
  defp describe(error), do: inspect(error) |> String.replace(~r/(apiKey=)[^&"\s]+/i, "\\1[redacted]")

  # Clients are shared and outlive any one caller, so a call may find one that has just started, has expired, or whose
  # session the server has dropped.  A fresh client is waited for and a dead one replaced, but a call is only retried
  # when it provably never ran, so a tool call is never sent twice.
  defp call(t, fun, retries \\ 1) do
    with {:ok, pid} <- Clients.ensure_started(t) do
      case ready(t) do
        :ok -> send_call(t, pid, fun, retries)
        {:error, {:exit, {:timeout, _}}} = err ->
          Clients.stop(pid)
          err
        err -> replace(t, pid, fun, retries, err)
      end
    end
  end

  defp send_call(t, pid, fun, retries) do
    case safe(fn -> fun.(Clients.name(t)) end) do
      {:error, {:exit, {:noproc, _}}} = err -> replace(t, pid, fun, retries, err)
      {:error, %Error{reason: :send_failure, data: %{original_reason: reason}}} = err ->
        if session_lost?(reason), do: replace(t, pid, fun, retries, err), else: err
      res -> res
    end
  end

  # the server turned the call away for its session, which the client won't open again by itself.  servers should
  # answer a 404, which anubis reports as an expired session, but some answer a 400 naming the session id
  defp session_lost?(:session_expired), do: true
  defp session_lost?({:http_error, 400, body}) when is_binary(body), do: body =~ ~r/session.?id/i
  defp session_lost?(_), do: false

  defp replace(t, pid, fun, retries, err) do
    Clients.stop(pid)
    if retries > 0, do: call(t, fun, retries - 1), else: err
  end

  defp ready(t), do: safe(fn -> Anubis.Client.await_ready(Clients.name(t), timeout: @ready_timeout) end)

  defp safe(fun) do
    fun.()
  catch
    :exit, reason -> {:error, {:exit, reason}}
  end

  defp concat_content(content) when is_list(content) do
    Enum.map(content, fn
      %{"type" => "text", "text" => t} -> t
      _ -> ""
    end)
    |> IO.iodata_to_binary()
  end
  defp concat_content(content) when is_binary(content), do: content
end
