defmodule ConsoleWeb.Plugs.DevboxSignIn do
  @moduledoc """
  Holds a user's own sign-in arriving from a devbox to that instance's owner and its runner's setting (see
  `Console.Devboxes.console_sign_in_allowed?/2`).  Egress tags every console request from a box with its instance, so a
  sign-in an agent finds in a box can't be used from it unless its DevboxRunner allows it.  Requests authenticated by the
  instance's own console token (`ConsoleWeb.Plugs.DevboxToken`) are the box's own and pass; so do unauthenticated
  ones, which have no sign-in to hold.
  """
  @behaviour Plug
  import Plug.Conn
  alias Console.Devboxes
  alias Console.Schema.{DevboxInstance, User}

  @impl Plug
  def init(opts), do: opts

  @impl Plug
  def call(conn, _opts) do
    with [id | _] <- get_req_header(conn, Devboxes.sign_in_header()),
         %User{} = user <- Guardian.Plug.current_resource(conn),
         false <- own_token?(conn, id),
         false <- Devboxes.console_sign_in_allowed?(id, user) do
      conn
      |> send_resp(403, "signing in to console from this devbox isn't allowed; an administrator can allow it with consoleSignIn on its DevboxRunner")
      |> halt()
    else
      _ -> conn
    end
  end

  defp own_token?(%{assigns: %{devbox_instance: %DevboxInstance{id: id}}}, id), do: true
  defp own_token?(_, _), do: false
end
