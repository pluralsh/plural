defmodule Console.GraphQl.ScopedTokensTest do
  use Console.DataCase, async: true
  alias Console.Schema.AccessToken.Scope

  @create_user """
    mutation Create($attrs: UserAttributes!) {
      createUser(attributes: $attrs) { id }
    }
  """
  @attrs %{"attrs" => %{"name" => "a user", "email" => "scoped@example.com", "password" => "strong password"}}

  defp admin(scopes), do: %{insert(:user, roles: %{admin: true}) | scopes: scopes}
  defp scope(api), do: [%Scope{api: api}]

  test "admin fields need a scope covering them" do
    for scopes <- [scope("cluster.read"), scope("user.read")] do
      {:ok, %{errors: [%{message: "token scopes not satisfied"} | _]}} = run_query(@create_user, @attrs, %{current_user: admin(scopes)})
    end

    {:ok, %{data: %{"createUser" => %{"id" => _}}}} = run_query(@create_user, @attrs, %{current_user: admin(scope("user.write"))})
  end

  test "unscoped admins, and scopes naming no api, are unrestricted" do
    for {scopes, i} <- Enum.with_index([nil, [], [%Scope{}]]) do
      attrs = put_in(@attrs["attrs"]["email"], "scoped#{i}@example.com")
      {:ok, %{data: %{"createUser" => %{"id" => _}}}} = run_query(@create_user, attrs, %{current_user: admin(scopes)})
    end
  end

  test "a field isn't checked against the api of the one before it" do
    svc = insert(:service)
    query = """
      query Services($id: ID!) {
        serviceDeployment(id: $id) { id }
        mcpToken
        cachedPods { metadata { name } }
      }
    """

    {:ok, %{data: data, errors: errors}} = run_query(query, %{"id" => svc.id}, %{current_user: admin(scope("service.read"))})
    assert data["serviceDeployment"]["id"] == svc.id
    refute data["mcpToken"]
    refute data["cachedPods"]
    assert length(errors) == 2
  end

  test "users can only update themselves with a scope for it" do
    query = """
      mutation Update($attrs: UserAttributes!) { updateUser(attributes: $attrs) { name } }
    """
    user = insert(:user)
    vars = %{"attrs" => %{"name" => "new"}}

    {:ok, %{errors: [_ | _]}} = run_query(query, vars, %{current_user: %{user | scopes: scope("service.read")}})
    {:ok, %{data: %{"updateUser" => %{"name" => "new"}}}} = run_query(query, vars, %{current_user: %{user | scopes: scope("user.write")}})
    {:ok, %{data: %{"updateUser" => %{"name" => "new"}}}} = run_query(query, vars, %{current_user: user})
  end
end
