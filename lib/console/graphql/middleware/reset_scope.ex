defmodule Console.Middleware.ResetScope do
  @moduledoc """
  Runs before everything else on a root field, to clear the api an earlier root field declared for a scoped token (see
  `Console.Middleware.Scope`).  Absinthe carries context changes over to later fields, so one that declares none would
  otherwise be checked against its neighbour's.
  """
  @behaviour Absinthe.Middleware
  alias Console.Schema.User

  def call(%{context: %{current_user: %User{scopes: [_ | _], api: api}}} = res, _) when not is_nil(api),
    do: put_in(res.context.current_user.api, nil)
  def call(res, _), do: res
end
