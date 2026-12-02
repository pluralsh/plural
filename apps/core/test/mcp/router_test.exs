defmodule Core.MCP.RouterTest do
  use Core.SchemaCase, async: false
  use Mimic
  import Plug.Test
  import Plug.Conn
  alias Core.MCP.{Jwt, Router}

  @opts Router.init([])

  describe "/mcp" do
    test "it rejects tokens without an allowed group" do
      expect(Jwt, :exchange, fn "token" -> {:ok, %{"groups" => ["eng"]}} end)

      conn = rpc("initialize", %{}) |> Router.call(@opts)

      assert conn.status == 403
    end

    test "it serves the mcp protocol over streamable http" do
      stub(Jwt, :exchange, fn "token" -> {:ok, %{"groups" => ["sales"]}} end)

      conn = rpc("initialize", %{
        "protocolVersion" => "2025-06-18",
        "capabilities" => %{},
        "clientInfo" => %{"name" => "test", "version" => "0.0.1"}
      }) |> Router.call(@opts)

      assert conn.status == 200
      assert decode(conn)["result"]["serverInfo"]["name"] == "Plural MCP Server"
      [session] = get_resp_header(conn, "mcp-session-id")

      rpc("notifications/initialized", nil, session) |> Router.call(@opts)

      conn = rpc("tools/list", %{}, session) |> Router.call(@opts)
      assert length(decode(conn)["result"]["tools"]) == 13
    end
  end

  defp rpc(method, params, session \\ nil) do
    body = %{"jsonrpc" => "2.0", "method" => method}
    body = if params, do: Map.merge(body, %{"id" => 1, "params" => params}), else: body

    conn(:post, "https://localhost/mcp", Jason.encode!(body))
    |> put_req_header("content-type", "application/json")
    |> put_req_header("accept", "application/json, text/event-stream")
    |> put_req_header("authorization", "Bearer token")
    |> then(& if session, do: put_req_header(&1, "mcp-session-id", session), else: &1)
  end

  # responses may come back as a json body or a single sse event depending on the transport
  defp decode(%{resp_body: "{" <> _ = body}), do: Jason.decode!(body)
  defp decode(%{resp_body: body}) do
    [_, data] = Regex.run(~r/^data: (.*)$/m, body)
    Jason.decode!(data)
  end
end
