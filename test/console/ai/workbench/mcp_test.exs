defmodule Console.AI.Workbench.MCPTest do
  use Console.DataCase, async: false
  use Mimic

  alias Console.AI.Workbench.MCP
  alias Console.Schema.{McpServer, WorkbenchTool}
  alias Console.Schema.DeploymentSettings.OauthToken

  Mimic.copy(Anubis.Client)
  Mimic.copy(Console.AI.Workbench.MCP.Clients)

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

  describe "tools with an output schema" do
    setup do
      stub(Console.AI.Workbench.MCP.Clients, :ensure_started, fn _ -> {:ok, self()} end)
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
