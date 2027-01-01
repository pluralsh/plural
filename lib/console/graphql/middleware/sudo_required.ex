defmodule Console.Middleware.SudoRequired do
  @moduledoc """
  Only lets a mutation through in sudo mode, a recent interactive re-login of the current user (see `Console.Sudo`).
  The error message is stable, the frontend matches on it to start the re-login.

  With `:session`, only callers whose context has `session_sudo: true` need it, see `Console.Sudo.session_required?/1`.
  With `:grants_admin`, only if the mutation's attributes also make a user an admin, or let others assume a service account.
  """
  @behaviour Absinthe.Middleware
  alias Console.Schema.User

  @error "sudo required: log in again to perform this action"

  def error(), do: @error

  def call(%{context: %{session_sudo: true}} = res, :session), do: call(res, [])
  def call(res, :session), do: res
  def call(%{arguments: %{attributes: attrs}} = res, :grants_admin) do
    case grants_admin?(attrs) do
      true -> call(res, :session)
      _ -> res
    end
  end
  def call(res, :grants_admin), do: res
  def call(%{context: %{current_user: %User{}, sudo: true}} = res, _), do: res
  def call(res, _), do: Absinthe.Resolution.put_result(res, {:error, @error})

  defp grants_admin?(%{roles: %{admin: true}}), do: true
  defp grants_admin?(%{assume_bindings: [_ | _]}), do: true
  defp grants_admin?(_), do: false
end
