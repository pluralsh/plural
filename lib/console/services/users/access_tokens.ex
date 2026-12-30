defmodule Console.Users.AccessTokens do
  alias Console.Schema.AccessToken.Scope

  @spec scopes_match?([Scope.t], binary, binary | nil) :: boolean
  def scopes_match?(scopes, apis, id) when is_list(apis) and is_list(scopes) do
    Enum.any?(apis, &scopes_match?(scopes, &1, id))
  end

  def scopes_match?(scopes, api, id) when is_list(scopes) do
    Enum.any?(scopes, &matches_api?(&1, api) && matches_id?(&1, id))
  end

  @doc "The ids a token's scopes limit it to for any of the given apis, or `:all`"
  @spec scoped_ids([Scope.t], [binary]) :: :all | [binary]
  def scoped_ids(scopes, apis) do
    scopes = Enum.filter(scopes, fn scope -> Enum.any?(apis, &matches_api?(scope, &1)) end)
    case Enum.any?(scopes, &matches_id?(&1, :any)) do
      true -> :all
      false -> Enum.flat_map(scopes, &List.wrap(&1.ids) ++ List.wrap(&1.identifier)) |> Enum.uniq()
    end
  end

  defp matches_api?(%Scope{api: api}, api) when is_binary(api), do: true
  defp matches_api?(%Scope{apis: [_ | _] = apis}, api), do: Enum.member?(apis, api)
  defp matches_api?(%Scope{api: nil, apis: nil}, _), do: true
  defp matches_api?(_, _), do: false

  defp matches_id?(_, nil), do: true
  defp matches_id?(%Scope{identifier: "*"}, _), do: true
  defp matches_id?(%Scope{ids: ["*"]}, _), do: true
  defp matches_id?(%Scope{ids: [_ | _] = ids}, id), do: Enum.member?(ids, id)
  defp matches_id?(%Scope{identifier: id}, id2) when is_binary(id), do: id == id2
  defp matches_id?(%Scope{identifier: nil, ids: nil}, _), do: true
  defp matches_id?(%Scope{identifier: nil, ids: []}, _), do: true
  defp matches_id?(_, _), do: false
end
