defmodule ConsoleWeb.OpenAPI.ScopeTest do
  use ConsoleWeb.ConnCase, async: true

  @lists ~w(
    /v1/api/serviceaccounts /v1/api/projects /v1/api/stacks
    /v1/api/cd/clusters /v1/api/cd/git/repositories /v1/api/cd/helm/repositories /v1/api/cd/services
    /v1/api/cd/globalservices /v1/api/cd/pipelines
    /v1/api/scm/connections /v1/api/scm/pullrequests /v1/api/scm/catalogs /v1/api/scm/prautomations
    /v1/api/ai/runtimes /v1/api/ai/runs /v1/api/ai/sessions /v1/api/ai/workbenches /v1/api/ai/devboxes /v1/api/ai/sentinels
  )

  setup do
    {:ok, user: admin_user()}
  end

  test "a token without an action's scope can't list anything", %{user: user} do
    token = token(user, api: "somethingElse")

    for path <- @lists do
      assert {path, %{"error" => "token scopes not satisfied"}} == {path, fetch(token, path, 401)}
    end
  end

  test "a wildcard or unscoped token can list everything", %{user: user} do
    for token <- [token(user, identifier: "*"), insert(:access_token, user: user)], path <- @lists do
      assert %{"data" => _} = fetch(token, path, 200)
    end
  end

  test "a token limited to some ids only lists those", %{user: user} do
    [repo, other] = insert_list(2, :git_repository)

    for scope <- [[api: "repos.read", identifier: repo.id], [apis: ["repos.read"], ids: [repo.id]]] do
      token = token(user, scope)
      assert %{"data" => [%{"id" => id}]} = fetch(token, "/v1/api/cd/git/repositories", 200)
      assert id == repo.id

      assert %{"id" => ^id} = fetch(token, "/v1/api/cd/git/repositories/#{repo.id}", 200)
      fetch(token, "/v1/api/cd/git/repositories/#{other.id}", 401)
      fetch(token, "/v1/api/cd/git/repositories/url?#{URI.encode_query(url: other.url)}", 401)
    end

    clusters = insert_list(2, :cluster)
    token = token(user, api: "cluster.read", identifier: hd(clusters).id)
    assert %{"data" => [%{"id" => id}]} = fetch(token, "/v1/api/cd/clusters", 200)
    assert id == hd(clusters).id
  end

  test "ids of other scopes don't widen a list", %{user: user} do
    [repo, other] = insert_list(2, :git_repository)
    token = insert(:access_token, user: user, scopes: [
      build(:scope, api: "repos.read", identifier: repo.id),
      build(:scope, api: "service.read", identifier: other.id),
      build(:scope, api: "cluster.read")
    ])

    assert %{"data" => [%{"id" => id}]} = fetch(token, "/v1/api/cd/git/repositories", 200)
    assert id == repo.id
  end

  defp token(user, scope), do: insert(:access_token, user: user, scopes: [build(:scope, scope)])

  defp fetch(token, path, status) do
    build_conn()
    |> add_auth_headers(token)
    |> get(path)
    |> json_response(status)
  end
end
