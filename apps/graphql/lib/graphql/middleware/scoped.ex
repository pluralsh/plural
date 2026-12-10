defmodule GraphQl.Middleware.Scoped do
  @moduledoc """
  Enforces access token scopes.  It runs on every root query, mutation and subscription field (see `GraphQl.middleware/3`),
  so scoped tokens are deny-by-default: a user authenticated with one can only resolve root fields that opt into one of
  the token's scopes via `meta scopes: [...]`.  Nested fields are reachable through a permitted root field.
  """
  @behaviour Absinthe.Middleware
  alias Core.Schema.User

  def call(%{context: %{current_user: %User{scopes: [_ | _] = scopes}}} = res, _) do
    case permitted?(res, scopes) do
      true -> res
      false -> Absinthe.Resolution.put_result(res, {:error, "this access token's scopes do not permit #{field_name(res)}"})
    end
  end
  def call(res, _), do: res

  @doc "whether any of the token's scopes is accepted by the field being resolved"
  def permitted?(%{definition: %{schema_node: %{identifier: identifier} = node}}, scopes) do
    case {to_string(identifier), Absinthe.Type.meta(node, :scopes)} do
      {"__" <> _, _} -> true # __typename and friends
      {_, [_ | _] = allowed} -> Enum.any?(scopes, &(&1 in allowed))
      _ -> false
    end
  end
  def permitted?(_, _), do: false

  defp field_name(%{definition: %{name: name}}), do: name
  defp field_name(_), do: "this field"
end
