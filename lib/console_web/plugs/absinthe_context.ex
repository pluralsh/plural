defmodule ConsoleWeb.Plugs.AbsintheContext do
  alias Console.Schema.User

  def init(opts), do: opts

  def call(conn, _opts) do
    case Guardian.Plug.current_resource(conn) do
      %User{} = current_user ->
        Absinthe.Plug.put_options(conn, context: %{
          current_user: current_user,
          sudo: sudo?(conn, current_user),
          session_sudo: Console.Sudo.session_required?(Guardian.Plug.current_claims(conn))
        })
      _ -> conn
    end
  end

  @doc "Sudo mode is proven by a sudo jwt of this same user next to the session, see `Console.Sudo`"
  def sudo?(conn, user) do
    case Plug.Conn.get_req_header(conn, Console.Sudo.header()) do
      [token] -> Console.Sudo.verify(token, user)
      _ -> false
    end
  end
end
