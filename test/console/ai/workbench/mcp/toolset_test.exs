defmodule Console.AI.Workbench.MCP.ToolsetTest do
  use Console.DataCase, async: true
  use Mimic
  alias Console.AI.Tool
  alias Console.AI.MCP.Tool, as: MCPToolSpec
  alias Console.AI.Workbench.MCP
  alias Console.AI.Workbench.MCP.Toolset
  alias Console.AI.Workbench.MCP.Toolset.Classify
  alias Console.AI.Tools.Workbench.Http
  alias Console.AI.Tools.Workbench.Infrastructure.Manifests
  alias Console.AI.Tools.Workbench.Integration.Docker.SearchTags
  alias Console.AI.Tools.Workbench.Observability
  alias Console.AI.Tools.Workbench.Observability.Plrl
  alias Console.Schema.WorkbenchTool
  alias Console.Schema.WorkbenchTool.Configuration
  alias Console.Schema.WorkbenchTool.Configuration.HttpConfiguration

  describe "filter/2" do
    test "matches the advertised MCP name after sanitizing dots" do
      dotted = http("search.prod")
      other = http("other")

      names =
        Toolset.filter([dotted, other], {:names, ["http_integration_search_prod"]})
        |> Enum.map(&Tool.name/1)

      assert names == ["http_integration_search.prod"]
    end

    test "matches the raw tool name as well" do
      dotted = http("search.prod")
      other = http("other")

      names =
        Toolset.filter([dotted, other], {:names, ["http_integration_search.prod"]})
        |> Enum.map(&Tool.name/1)

      assert names == ["http_integration_search.prod"]
    end

    test "classifies docker/oci tools as both infrastructure and integration" do
      docker = %SearchTags{
        tool: %WorkbenchTool{
          name: "hub",
          tool: :docker,
          categories: [:integration]
        }
      }
      other = http("other")

      infra =
        Toolset.filter([docker, other], {:categories, [:infrastructure]})
        |> Enum.map(&Tool.name/1)

      integration =
        Toolset.filter([docker, other], {:categories, [:integration]})
        |> Enum.map(&Tool.name/1)

      assert infra == ["docker_hub_search_tags"]
      assert "docker_hub_search_tags" in integration
      assert "http_integration_other" in integration
    end

    test "classifies builtin observability tools into granular categories" do
      tools = [Plrl.Metrics, Plrl.Logs, Observability.Traces]

      assert Toolset.filter(tools, {:categories, [:metrics]}) == [Plrl.Metrics]
      assert Toolset.filter(tools, {:categories, [:logs]}) == [Plrl.Logs]
      assert Toolset.filter(tools, {:categories, [:traces]}) == [Observability.Traces]
      assert Toolset.filter(tools, {:categories, [:observability]}) == tools
    end

    test "always denies gitops manifests from MCP export" do
      manifests = %Manifests{}

      assert Toolset.filter([manifests], :all) == []
      assert Toolset.filter([manifests], {:names, ["gitops_manifests"]}) == []
    end
  end

  describe "mcp_index/1" do
    test "indexes by the sanitized MCP name" do
      tool = http("search.prod")

      assert {:ok, %{"http_integration_search_prod" => ^tool}} = Toolset.mcp_index([tool])
    end

    test "errors when distinct names sanitize to the same MCP name" do
      dotted = http("my.tool")
      underscored = http("my_tool")

      assert {:error, message} = Toolset.mcp_index([dotted, underscored])
      assert message =~ "collision"
      assert message =~ "http_integration_my.tool"
      assert message =~ "http_integration_my_tool"
      assert message =~ "both map to http_integration_my_tool"
    end
  end

  describe "tools/3" do
    test "exposes plrl_service read-only on a workbench with services, scoped to the user's access" do
      user = insert(:user)
      bench = insert(:workbench, configuration: %{infrastructure: %{services: true}})
      cluster = insert(:cluster, read_bindings: [%{user_id: user.id}])
      service = insert(:service, cluster: cluster)
      hidden = insert(:service)

      tools = Toolset.tools(bench, user) |> Toolset.filter({:categories, [:infrastructure]})
      assert {:ok, %{"plrl_service" => tool}} = Toolset.mcp_index(tools)

      assert {:ok, parsed} = Tool.validate(tool, %{"service_id" => service.id})
      assert {:ok, content} = Tool.implement(tool, parsed)
      assert content =~ service.name

      assert {:ok, parsed} = Tool.validate(tool, %{"service_id" => hidden.id})
      assert {:error, _} = Tool.implement(tool, parsed)
    end

    test "leaves plrl_service out of a workbench without services" do
      user = insert(:user)
      bench = insert(:workbench, configuration: %{infrastructure: %{services: false, stacks: true}})

      names = Toolset.tools(bench, user) |> Toolset.filter(:all) |> Enum.map(&Toolset.mcp_name/1)
      refute "plrl_service" in names
      assert "plrl_stack" in names
    end

    test "exposes the tools MCP servers mark read-only, and the rest only as edits for writers" do
      cached()
      bench = insert(:workbench)
      for {type, attrs} <- [mcp: [mcp_server: insert(:mcp_server, name: "s")], linear: [], atlassian: []] do
        tool = insert(:workbench_tool, [tool: type, name: "t"  <> to_string(type)] ++ attrs)
        insert(:workbench_tool_association, workbench: bench, tool: tool)
      end

      expect(MCP, :list_tools, 3, fn _ ->
        {:ok, [spec("get", %{"readOnlyHint" => true}), spec("save", %{"readOnlyHint" => false}), spec("unmarked")]}
      end)
      stub(MCP, :warm, fn _ -> :ok end)

      reads = ~w(mcp_tmcp_get linear_tlinear_get atlassian_tatlassian_get)
      edits = for t <- ~w(mcp_tmcp linear_tlinear atlassian_tatlassian), n <- ~w(save unmarked), do: "#{t}_#{n}"
      names = fn user, opts ->
        for %Console.AI.Tools.Workbench.MCP{} = tool <- Toolset.tools(bench, user, opts), do: Toolset.mcp_name(tool)
      end

      writer = insert(:user, roles: %{admin: true})
      assert names.(writer, []) == reads
      assert Enum.sort(names.(writer, edits: true)) == Enum.sort(reads ++ edits)
      assert names.(insert(:user), edits: true) == reads
    end

    test "every tool of a server set to confirm needs an approval, whatever it says" do
      cached()
      bench = insert(:workbench)
      tool = insert(:workbench_tool, tool: :mcp, name: "ask", mcp_server: insert(:mcp_server, confirm: true))
      insert(:workbench_tool_association, workbench: bench, tool: tool)
      expect(MCP, :list_tools, fn _ -> {:ok, [spec("get", %{"readOnlyHint" => true})]} end)
      stub(MCP, :warm, fn _ -> :ok end)
      admin = insert(:user, roles: %{admin: true})

      refute "mcp_ask_get" in Enum.map(Toolset.tools(bench, admin), &Toolset.mcp_name/1)
      found = Toolset.tools(bench, admin, edits: true) |> Enum.find(&Toolset.mcp_name(&1) == "mcp_ask_get")
      assert Console.AI.Workbench.MCP.Edits.edit?(found)
    end

    test "a server's names that sanitize alike don't break the toolset" do
      cached()
      bench = insert(:workbench)
      insert(:workbench_tool_association, workbench: bench, tool: insert(:workbench_tool, tool: :linear, name: "l"))
      hint = %{"readOnlyHint" => true}
      expect(MCP, :list_tools, fn _ -> {:ok, [spec("get.issue", hint), spec("get_issue", hint)]} end)

      assert {:ok, %{"linear_l_get_issue" => _}} = Toolset.tools(bench, insert(:user)) |> Toolset.mcp_index()
    end

    test "exa's tools are read-only whether or not it marks them" do
      {user, bench, exa} = exa_bench()

      # listed once, and then served from the cache
      expect(MCP, :list_tools, fn %{id: id} ->
        assert id == exa.id
        {:ok, [spec("web_search_exa"), spec("web_fetch_exa")]}
      end)

      # a cached listing doesn't touch the client, so it's warmed for the calls to come
      expect(MCP, :warm, 3, fn %{id: id} -> assert id == exa.id; :ok end)

      for opts <- [[], [], [readonly: false]] do
        tools = Toolset.tools(bench, user, opts) |> Toolset.filter({:categories, [:search]})
        assert Enum.map(tools, &Toolset.mcp_name/1) == ["exa_web_web_search_exa", "exa_web_web_fetch_exa"]
        assert Enum.all?(tools, &Classify.readonly?/1)
      end

      expect(MCP, :invoke, fn %{id: id}, "web_search_exa", %{"query" => "elixir"} ->
        assert id == exa.id
        {:ok, "results"}
      end)

      [search | _] = Toolset.tools(bench, user) |> Toolset.filter({:categories, [:search]})
      assert Tool.json_schema(search) == spec("web_search_exa").input_schema
      {:ok, parsed} = Tool.validate(search, %{"query" => "elixir"})
      assert {:ok, "results"} = Tool.implement(search, parsed)
    end

    test "keeps the workbench's other tools when exa can't be listed, without asking again straight away" do
      failures = [err: fn -> {:error, "unreachable"} end, raise: fn -> raise "boom" end, exit: fn -> exit(:noproc) end]
      for {name, failure} <- failures do
        {user, bench, _} = exa_bench("#{name}")
        expect(MCP, :list_tools, fn _ -> failure.() end)

        for _ <- 1..2 do
          names = Toolset.tools(bench, user) |> Enum.map(&Toolset.mcp_name/1)
          assert "plrl_stack" in names
          refute Enum.any?(names, &String.starts_with?(&1, "exa_"))
        end
      end
    end

    test "doesn't wait on an exa that never answers" do
      {user, bench, _} = exa_bench()
      expect(MCP, :list_tools, fn _ -> Process.sleep(:infinity) end)

      for _ <- 1..2 do
        names = Toolset.tools(bench, user) |> Enum.map(&Toolset.mcp_name/1)
        assert "plrl_stack" in names
        refute Enum.any?(names, &String.starts_with?(&1, "exa_"))
      end
    end
  end

  defp exa_bench(name \\ "web") do
    cached()
    bench = insert(:workbench, configuration: %{infrastructure: %{stacks: true}})
    exa = insert(:workbench_tool, tool: :exa, name: name, categories: [:search])
    insert(:workbench_tool_association, workbench: bench, tool: exa)
    {insert(:user), bench, exa}
  end

  # the test environment's cache never stores anything
  defp cached() do
    {:ok, store} = Agent.start_link(fn -> %{} end)
    stub(Console.TestCache, :get, fn key -> Agent.get(store, & &1[key]) end)
    stub(Console.TestCache, :put, fn key, val, _ -> Agent.update(store, &Map.put(&1, key, val)) end)
  end

  defp spec(name, annotations \\ %{}) do
    %MCPToolSpec{
      name: name,
      annotations: annotations,
      description: "the #{name} tool",
      input_schema: %{"type" => "object", "properties" => %{"query" => %{"type" => "string"}}}
    }
  end

  defp http(name) do
    %Http{
      tool: %WorkbenchTool{
        name: name,
        tool: :http,
        configuration: %Configuration{
          http: %HttpConfiguration{method: :get, url: "https://example.com"}
        }
      }
    }
  end
end
