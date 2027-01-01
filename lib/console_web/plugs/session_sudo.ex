defmodule ConsoleWeb.Plugs.SessionSudo do
  @moduledoc """
  The rest api's counterpart of `middleware SudoRequired, :session`: refuses a login session that isn't in sudo mode, and
  lets any other credential through, see `Console.Sudo.session_required?/1`.
  """
  alias ConsoleWeb.Plugs.AbsintheContext
  alias Console.Middleware.SudoRequired

  def init(opts), do: opts

  def call(conn, _) do
    user = Guardian.Plug.current_resource(conn)
    case Console.Sudo.session_required?(Guardian.Plug.current_claims(conn)) and not AbsintheContext.sudo?(conn, user) do
      true ->
        ConsoleWeb.FallbackController.call(conn, {:error, SudoRequired.error()})
        |> Plug.Conn.halt()
      false -> conn
    end
  end
end
