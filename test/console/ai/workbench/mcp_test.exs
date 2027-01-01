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
  end
end
