defmodule ConsoleWeb.Plugs.RefreshCookie do
  @moduledoc """
  Keeps the refresh token of a browser session in an `HttpOnly` cookie, where page scripts can't read it.

  It's opt in: only a client sending the `x-plural-refresh-cookie: true` header gets the cookie, and its responses then
  leave `refreshToken` null.  Any other client (older frontends, scripts, api clients) still gets its token in the
  response body, and has any cookie it sends ignored.

  The header also guards the cookie against forged requests next to `SameSite=Strict`: another origin can't send it, as
  our CORS policy doesn't allow it.

  `Console.Middleware.RefreshCookie` decides what happens to the cookie, and `before_send/2` writes it to the response.
  """
  import Plug.Conn
  alias Console.Schema.RefreshToken

  @behaviour Plug

  @header "x-plural-refresh-cookie"
  @cookie "plrl-refresh-token"
  # only graphql ever needs it, so no other route sees it
  @opts [path: "/gql", http_only: true, secure: true, same_site: "Strict"]

  def header(), do: @header
  def cookie(), do: @cookie

  @impl true
  def init(opts), do: opts

  @impl true
  def call(conn, _) do
    case get_req_header(conn, @header) do
      ["true"] ->
        conn = fetch_cookies(conn)
        Absinthe.Plug.assign_context(conn, :refresh_cookie, %{token: conn.req_cookies[@cookie]})
      _ -> conn
    end
  end

  @doc "The `before_send` hook of the graphql endpoint"
  def before_send(conn, %Absinthe.Blueprint{execution: %{context: %{refresh_cookie: %{write: write}}}}),
    do: write_cookie(conn, write)
  def before_send(conn, _), do: conn

  defp write_cookie(conn, {:set, token}),
    do: put_resp_cookie(conn, @cookie, token, [{:max_age, RefreshToken.max_age()} | @opts])
  defp write_cookie(conn, :delete), do: delete_resp_cookie(conn, @cookie, @opts)
end
