defmodule Console.Middleware.RefreshCookie do
  @moduledoc """
  Runs after a resolver that starts, renews (`:refresh`) or (with `:logout`) ends a session, and moves its refresh token from the
  response into the `HttpOnly` cookie for clients that opted into it, see `ConsoleWeb.Plugs.RefreshCookie`.
  """
  @behaviour Absinthe.Middleware
  alias Console.Schema.{User, RefreshToken, TokenHash}

  # even when the logout itself fails, eg because the jwt already expired
  def call(%{context: %{refresh_cookie: _}} = res, :logout), do: write(res, :delete)

  def call(%{context: %{refresh_cookie: _}, value: %User{refresh_token: %RefreshToken{} = token} = user} = res, _),
    do: write(%{res | value: %{user | refresh_token: nil}}, {:set, TokenHash.reveal(token)})

  # the token in the cookie is still good
  def call(res, :refresh), do: res

  # a session without a refresh token must not be renewed with the cookie of whoever was logged in before
  def call(%{context: %{refresh_cookie: _}, value: %User{}} = res, _), do: write(res, :delete)
  def call(res, _), do: res

  defp write(%{context: %{refresh_cookie: cookie} = ctx} = res, write),
    do: %{res | context: %{ctx | refresh_cookie: Map.put(cookie, :write, write)}}
end
