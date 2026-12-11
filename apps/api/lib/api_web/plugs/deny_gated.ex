defmodule ApiWeb.Plugs.DenyGated do
  @moduledoc """
  Rejects requests from sessions that still owe an email verification or mfa setup (see `Core.Gate`).  The graphql
  api enforces this per field with `GraphQl.Middleware.Gated`, every other authenticated route is closed outright.
  """
  import Plug.Conn
  alias Core.Schema.User

  def init(opts), do: opts

  def call(conn, _) do
    case Guardian.Plug.current_resource(conn) do
      %User{gate: gate} when gate not in [:ok, nil] ->
        conn
        |> put_resp_content_type("application/json")
        |> send_resp(403, Jason.encode!(%{message: "this session must complete #{gate} before it can be used"}))
        |> halt()
      _ -> conn
    end
  end
end
