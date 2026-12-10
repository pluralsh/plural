defmodule ApiWeb.Plugs.DenyScoped do
  @moduledoc """
  Rejects requests authenticated with a scoped access token.  Scopes are only enforced by the graphql api, so every
  other authenticated route must refuse them outright rather than treat them as full-access credentials.
  """
  import Plug.Conn
  alias Core.Schema.User

  def init(opts), do: opts

  def call(conn, _) do
    case Guardian.Plug.current_resource(conn) do
      %User{scopes: [_ | _]} ->
        conn
        |> put_resp_content_type("application/json")
        |> send_resp(403, Jason.encode!(%{message: "this access token is scoped and cannot be used here"}))
        |> halt()
      _ -> conn
    end
  end
end
