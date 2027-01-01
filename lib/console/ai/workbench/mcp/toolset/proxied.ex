defmodule Console.AI.Workbench.MCP.Toolset.Proxied do
  @moduledoc """
  The tools a workbench can re-export from the MCP servers behind its `WorkbenchTool`s.

  An allowlist on purpose, by integration and by tool: other MCP servers can have mutating tools, which are only
  safe behind an approval, so they're left out until someone decides otherwise.  Console makes the upstream call,
  so the integration's credentials are never handed to the caller.

  Toolsets are built while a caller's session starts, so listing is bounded and cached, and a server that's slow
  or down only costs the session its own tools.
  """
  require Logger
  alias Console.AI.MCP.Tool
  alias Console.AI.Tools.Workbench.MCP, as: MCPTool
  alias Console.AI.Workbench.MCP
  alias Console.Schema.WorkbenchTool

  @local_cache Console.conf(:local_cache)

  @exported %{exa: ~w(web_search_exa web_fetch_exa)}

  @timeout :timer.seconds(5)
  @ttl :timer.minutes(30)
  @error_ttl :timer.minutes(1)

  @doc "Whether an MCP-backed tool is one a workbench can re-export."
  @spec exported?(term) :: boolean
  def exported?(%MCPTool{tool: %WorkbenchTool{} = tool, mcp_tool: %Tool{name: name}}), do: name in exported(tool)
  def exported?(_), do: false

  @doc "The exported tools as their servers describe them, ready to be called."
  @spec tools([WorkbenchTool.t]) :: [struct]
  def tools(tools) do
    exporting(tools)
    |> Task.async_stream(&list/1, timeout: @timeout, on_timeout: :kill_task, max_concurrency: 10)
    |> Enum.zip(exporting(tools))
    |> Enum.flat_map(fn
      {{:ok, {:ok, found}}, tool} -> Enum.map(found, & %MCPTool{tool: tool, mcp_tool: &1})
      {{:ok, :error}, _} -> []
      {{:exit, _}, tool} ->
        failed(tool, "timed out")
        []
    end)
    |> Enum.filter(&exported?/1)
  end

  @doc "The exported tools by name alone, without reaching their servers."
  @spec names([WorkbenchTool.t]) :: [struct]
  def names(tools) do
    for tool <- exporting(tools), name <- exported(tool),
      do: %MCPTool{tool: tool, mcp_tool: %Tool{name: name}}
  end

  defp exporting(tools), do: Enum.filter(tools, &exported(&1) != [])

  defp exported(%WorkbenchTool{tool: type}), do: Map.get(@exported, type, [])

  defp list(%WorkbenchTool{} = tool) do
    with nil <- @local_cache.get(cache_key(tool)),
         {:ok, found} <- fetch(tool) do
      @local_cache.put(cache_key(tool), {:ok, found}, ttl: @ttl)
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
    @local_cache.put(cache_key(tool), :error, ttl: @error_ttl)
    :error
  end

  defp cache_key(%WorkbenchTool{id: id, tool: type, configuration: conf}),
    do: {:workbench_proxied_tools, id, :erlang.phash2({type, conf})}
end
