defmodule Core.MCP.Router do
  use Plug.Router
  alias Core.MCP.Jwt

  plug Plug.Logger, log: :info
  plug Plug.SSL, rewrite_on: [
    :x_forwarded_proto,
    :x_forwarded_host,
    :x_forwarded_port
  ]

  # authorize before parsing so unauthenticated bodies are never read
  plug :authorize

  plug Plug.Parsers,
   parsers: [:urlencoded, :json],
   pass: ["text/*"],
   json_decoder: Jason

  plug :match
  plug :dispatch

  forward "/mcp", to: Anubis.Server.Transport.StreamableHTTP.Plug, init_opts: [server: Core.MCP.Server]
  # the pre-anubis url, kept so existing client configs work; it serves streamable http, not legacy sse
  forward "/sse", to: Anubis.Server.Transport.StreamableHTTP.Plug, init_opts: [server: Core.MCP.Server]

  match _ do
   send_resp(conn, 404, "Not found")
  end

  def authorize(conn, _) do
    with ["Bearer " <> token | _] <- get_req_header(conn, "authorization"),
         true <- authorized?(token) do
      conn
    else
      _ ->
        send_resp(conn, 403, "unauthorized")
        |> halt()
    end
  end

  @groups ~w(sales ops)

  defp authorized?(token) do
    case Jwt.exchange(token) do
      {:ok, %{"admin" => true}} -> true
      {:ok, %{"groups" => groups}} -> Enum.any?(groups, & &1 in @groups)
      _ -> false
    end
  end
end
