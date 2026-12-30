defmodule Console.Middleware.AdminRequired do
  @behaviour Absinthe.Middleware
  alias Console.Schema.User
  alias Console.Users.AccessTokens

  # a scoped token is only an admin for what its scopes cover, so fields using this declare theirs with
  # `Console.Middleware.Scope` first
  def call(%{context: %{current_user: %User{roles: %{admin: true}, scopes: [_ | _] = scopes, api: api}}} = res, _config) do
    case AccessTokens.scopes_match?(scopes, api, nil) do
      true -> res
      false -> Absinthe.Resolution.put_result(res, {:error, "token scopes not satisfied"})
    end
  end
  def call(%{context: %{current_user: %User{roles: %{admin: true}}}} = res, _config), do: res
  def call(resolution, _) do
    Absinthe.Resolution.put_result(resolution, {:error, "you must be an admin to perform this action"})
  end
end
