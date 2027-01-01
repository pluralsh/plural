defmodule Console.Middleware.SudoRequired do
  @moduledoc """
  Only lets a mutation through in sudo mode, a recent interactive re-login of the current user (see `Console.Sudo`).
  The error message is stable, the frontend matches on it to start the re-login.

  With `:session`, only callers whose context has `session_sudo: true` need it, see `Console.Sudo.session_required?/1`.
  """
  @behaviour Absinthe.Middleware
  alias Console.Schema.User

  @error "sudo required: log in again to perform this action"

  def error(), do: @error

  def call(%{context: %{session_sudo: true}} = res, :session), do: call(res, [])
  def call(res, :session), do: res
  def call(%{context: %{current_user: %User{}, sudo: true}} = res, _), do: res
  def call(res, _), do: Absinthe.Resolution.put_result(res, {:error, @error})
end
