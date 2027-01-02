defmodule Console.AI.Workbench.MCPTest do
  use Console.DataCase, async: false
  use Mimic

  alias Anubis.Client.Authorization.Challenge
  alias Console.AI.Workbench.MCP
  alias Console.Schema.{McpServer, WorkbenchTool}
  alias Console.Schema.DeploymentSettings.OauthToken

  test "initializes a workbench MCP transport with an exchanged OAuth token" do
    stub(Console.Cache, :get, fn _ ->
      %OAuth2.AccessToken{
        access_token: "mcp-access-token",
        expires_at: nil,
        refresh_token: nil,
        token_type: "Bearer",
        other_params: %{}
      }
    end)

    server = %McpServer{
      protocol: :streamable_http,
      url: "https://mcp.example.com/mcp",
      authentication: %McpServer.Authentication{
        oauth: %OauthToken{
          token_url: "https://identity.example.com/oauth2/token",
          client_id: "mcp-client",
          client_secret: "mcp-secret"
        }
      }
    }

    tool = %WorkbenchTool{tool: :mcp, mcp_server: server}

    assert {:streamable_http, options} = MCP.transport(tool)
    assert options[:base_url] == "https://mcp.example.com"
    assert options[:headers] == %{"Authorization" => "Bearer mcp-access-token"}
  end

  test "errors don't carry the api key in an exa url" do
    exa = insert(:workbench_tool, tool: :exa, name: "web", configuration: %{exa: %{api_key: "exa-secret"}})
    {:streamable_http, opts} = MCP.transport(exa)
    url = opts[:base_url] <> opts[:mcp_path]
    assert url =~ "exa-secret"

    stub(MCP.Clients, :ensure_started, fn _ -> {:ok, self()} end)
    stub(MCP.Clients, :stop, fn _ -> :ok end)
    stub(Anubis.Client, :await_ready, fn _, _ -> :ok end)
    stub(Anubis.Client, :call_tool, fn _, _, _ ->
      {:error, {:authorization_required, Challenge.from_response(url, 401, [])}}
    end)

    assert {:error, message} = MCP.invoke(exa, "web_search_exa", %{"query" => "elixir"})
    assert message =~ "authorization_required"
    refute message =~ "exa-secret"
    assert {:error, message} = MCP.invoke_structured(exa, "web_search_exa", %{"query" => "elixir"})
    refute message =~ "exa-secret"
  end

  describe "tools with an output schema" do
    setup do
      stub(MCP.Clients, :ensure_started, fn _ -> {:ok, self()} end)
      stub(Anubis.Client, :await_ready, fn _, _ -> :ok end)
      schema = %{"type" => "object", "properties" => %{"temp" => %{"type" => "number"}}}
      mcp_tool = Console.AI.MCP.Tool.new(%{"name" => "weather", "inputSchema" => %{}, "outputSchema" => schema})
      {:ok, schema: schema, tool: %Console.AI.Tools.Workbench.MCP{tool: %WorkbenchTool{id: "id", tool: :mcp, name: "wx"}, mcp_tool: mcp_tool, input: %{}}}
    end

    test "are structured, unlike those without one", %{schema: schema, tool: tool} do
      assert Console.AI.Tool.output_schema(tool) == schema
      refute Console.AI.Tool.structured?(put_in(tool.mcp_tool.output_schema, nil))
    end

    test "return their structured content", %{tool: tool} do
      expect(Anubis.Client, :call_tool, fn _, "weather", _ ->
        {:ok, %Anubis.MCP.Response{result: %{"content" => [%{"type" => "text", "text" => "warm"}], "structuredContent" => %{"temp" => 21}}}}
      end)
      assert Console.AI.Tool.implement(tool, tool) == {:ok, ~s({"temp":21})}
    end

    test "return errors as errors", %{tool: tool} do
      expect(Anubis.Client, :call_tool, fn _, _, _ ->
        {:ok, %Anubis.MCP.Response{result: %{"isError" => true, "content" => [%{"type" => "text", "text" => "no such city"}]}, is_error: true}}
      end)
      assert {:error, message} = Console.AI.Tool.implement(tool, tool)
      assert message =~ "no such city"
    end
  end
end
