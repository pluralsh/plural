defmodule Console.AI.Workbench.MCP.Toolset.Proxied do
  @moduledoc """
  The tools a workbench re-exports from the MCP servers behind its `WorkbenchTool`s (custom servers, Linear,
  Atlassian and Exa).  Console makes the upstream call, so a server's credentials are never handed to the caller.

  A tool runs directly only if its server marks it read-only.  Anything else is assumed to mutate, so it's one of
  `Console.AI.Workbench.MCP.Edits`, which gates every call on an approval.  The mark is the server's own claim,
  trusted because an admin attached the server: setting `confirm` on an `McpServer` has every call approved instead.

  Toolsets are built while a caller's session starts, so listing is bounded and cached, and a server that's slow
  or down only costs the session its own tools.
  """
  require Logger
  alias Console.AI.MCP.Tool
  alias Console.AI.Tools.Workbench.MCP, as: MCPTool
  alias Console.AI.Workbench.MCP
  alias Console.AI.Workbench.MCP.{Clients, Toolset}
  alias Console.Schema.{McpServer, WorkbenchTool}

  # shared across replicas, as the devbox page attributes calls with listings another replica's session fetched
  @cache Console.conf(:multilevel_cache)

  # known to be read-only whether or not their server says so
  @readonly %{exa: ~w(web_search_exa web_fetch_exa)}

  @timeout :timer.seconds(5)
  @ttl :timer.minutes(30)
  @error_ttl :timer.minutes(1)

  @doc "Whether an MCP-backed tool only reads, and so can be called without an approval."
  @spec readonly?(term) :: boolean
  def readonly?(%MCPTool{tool: %WorkbenchTool{mcp_server: %McpServer{confirm: true}}}), do: false
  def readonly?(%MCPTool{mcp_tool: %Tool{annotations: %{"readOnlyHint" => true}}}), do: true
  def readonly?(%MCPTool{tool: %WorkbenchTool{tool: type}, mcp_tool: %Tool{name: name}}),
    do: name in Map.get(@readonly, type, [])
  def readonly?(_), do: false

  @doc "Every tool of the MCP-backed `tools`, as their servers describe them.  `mcp_server` must be preloaded."
  @spec tools([WorkbenchTool.t]) :: [struct]
  def tools(tools) do
    tools = Enum.filter(tools, &MCP.mcp?/1)

    Task.async_stream(tools, &list/1, timeout: @timeout, on_timeout: :kill_task, max_concurrency: 10)
    |> Enum.zip(tools)
    |> Enum.flat_map(fn
      {{:ok, listing}, tool} -> expand(tool, listing)
      {{:exit, _}, tool} -> expand(tool, failed(tool, "timed out"))
    end)
  end

  @doc """
  The tools already known from an earlier listing, without waiting on any server.  Servers that haven't been listed
  lately are listed in the background, for the next caller.
  """
  @spec known([WorkbenchTool.t]) :: [struct]
  def known(tools) do
    Enum.filter(tools, &MCP.mcp?/1)
    |> Enum.flat_map(fn tool ->
      case @cache.get(cache_key(tool)) do
        nil ->
          Task.Supervisor.start_child(Console.AI.TaskSupervisor, fn -> tools([tool]) end)
          []
        listing -> expand(tool, listing)
      end
    end)
  end

  # names that read the same once sanitized would fail the whole toolset, and aren't the workbench's to rename
  defp expand(tool, {:ok, found}) do
    Enum.map(found, & %MCPTool{tool: tool, mcp_tool: &1})
    |> Enum.uniq_by(&Toolset.mcp_name/1)
  end
  defp expand(_, _), do: []

  defp list(%WorkbenchTool{} = tool) do
    with nil <- @cache.get(cache_key(tool)),
         {:ok, found} <- fetch(tool) do
      @cache.put(cache_key(tool), {:ok, found}, ttl: @ttl)
      {:ok, found}
    else
      {:error, error} -> failed(tool, error)
      # the listing can outlive the client, so bring it back before the session's first call needs it
      {:ok, _} = cached ->
        MCP.warm(tool)
        cached
      :error -> :error
    end
  end

  # the task is linked to the session being set up, which a crash here mustn't take down
  defp fetch(tool) do
    MCP.list_tools(tool)
  rescue
    err -> {:error, Exception.message(err)}
  catch
    kind, _ -> {:error, "#{kind} while listing tools"}
  end

  # remembered briefly, so callers that build a toolset per request don't each wait on a server that's down
  defp failed(%WorkbenchTool{} = tool, error) do
    Logger.warning("leaving #{tool.tool} tool #{tool.name} out of the workbench's MCP tools: #{error}")
    @cache.put(cache_key(tool), :error, ttl: @error_ttl)
    :error
  end

  defp cache_key(%WorkbenchTool{} = tool),
    do: {:workbench_proxied_tools, Clients.key(tool), Clients.fingerprint(tool)}
end
