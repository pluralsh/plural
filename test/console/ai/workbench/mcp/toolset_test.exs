defmodule Console.AI.Workbench.MCP.ToolsetTest do
  use Console.DataCase, async: true
  alias Console.AI.Tool
  alias Console.AI.Workbench.MCP.Toolset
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
