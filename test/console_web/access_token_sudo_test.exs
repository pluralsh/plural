defmodule ConsoleWeb.AccessTokenSudoTest do
  # creating access tokens from a login session, over every route that can
  use ConsoleWeb.ChannelCase, async: false
  import Plug.Conn
  import Phoenix.ConnTest, except: [connect: 2, connect: 3]
  alias Console.Guardian
  alias Console.Schema.AccessToken

  @endpoint ConsoleWeb.Endpoint
  @sudo_error "sudo required: log in again to perform this action"
  @create "mutation { createAccessToken { id token } }"
  @for_sa "mutation Create($id: ID!) { serviceAccountAccessToken(id: $id, attributes: {}) { token } }"
  @old_for_sa "mutation Create($id: ID!) { createServiceAccountToken(id: $id) { token } }"

  setup do
    put_conf(:plural_login, true)
    put_conf(:oidc_providers, [plural: [client_id: "client-id", client_secret: "secret"]])

    user = insert(:user, roles: %{admin: true})
    {:ok, jwt, _} = Guardian.encode_and_sign(user, Guardian.session_claims())
    {:ok, sudo, _} = Guardian.encode_and_sign(user, %{}, token_type: Guardian.sudo_typ())
    sa = insert(:user, service_account: true, assume_bindings: [%{user_id: user.id}])
    {:ok, user: user, jwt: jwt, sudo: sudo, sa: sa}
  end

  test "a login session needs sudo mode", %{jwt: jwt, sudo: sudo, sa: sa} do
    for query <- [@create, @for_sa, @old_for_sa] do
      assert %{"errors" => [%{"message" => @sudo_error}]} = gql(query, %{id: sa.id}, "Bearer #{jwt}")
      refute Console.Repo.exists?(AccessToken)

      assert %{"data" => data} = res = gql(query, %{id: sa.id}, "Bearer #{jwt}", sudo)
      refute res["errors"]
      assert [%{"token" => "console-" <> _}] = Map.values(data)
      Console.Repo.delete_all(AccessToken)
    end
  end

  test "federated credentials need it too, but not from an access token", %{user: user, jwt: jwt, sudo: sudo} do
    create = "mutation Create($attrs: FederatedCredentialAttributes!) { createFederatedCredential(attributes: $attrs) { id } }"
    update = "mutation Update($id: ID!, $attrs: FederatedCredentialAttributes!) { updateFederatedCredential(id: $id, attributes: $attrs) { id } }"
    attrs = %{issuer: "https://token.actions.githubusercontent.com", userId: user.id, scopes: ["service.read"], claimsLike: Jason.encode!(%{sub: "repo:org/repo:.*"})}

    assert %{"errors" => [%{"message" => @sudo_error}]} = gql(create, %{attrs: attrs}, "Bearer #{jwt}")
    refute Console.Repo.exists?(Console.Schema.FederatedCredential)

    assert %{"data" => %{"createFederatedCredential" => %{"id" => id}}} = gql(create, %{attrs: attrs}, "Bearer #{jwt}", sudo)
    assert %{"errors" => [%{"message" => @sudo_error}]} = gql(update, %{id: id, attrs: attrs}, "Bearer #{jwt}")

    token = insert(:access_token, user: user)
    for {query, vars} <- [{create, %{attrs: attrs}}, {update, %{id: id, attrs: attrs}}],
      do: refute gql(query, vars, "Token #{token.token}")["errors"]
  end

  test "making someone an admin needs it too, but no other change does", %{user: user, jwt: jwt, sudo: sudo} do
    other = insert(:user)
    update = "mutation Update($id: ID!, $attrs: UserAttributes!) { updateUser(id: $id, attributes: $attrs) { id } }"
    create = "mutation Create($attrs: UserAttributes!) { createUser(attributes: $attrs) { id } }"
    service_account = "mutation Create($attrs: ServiceAccountAttributes!) { createServiceAccount(attributes: $attrs) { id } }"
    admin = %{id: other.id, attrs: %{roles: %{admin: true}}}

    assert %{"errors" => [%{"message" => @sudo_error}]} = gql(update, admin, "Bearer #{jwt}")
    refute match?(%{admin: true}, refetch(other).roles)

    for {query, attrs} <- [
      {create, %{name: "a", email: "a@example.com", roles: %{admin: true}}},
      {service_account, %{name: "b", email: "b@example.com", roles: %{admin: true}}},
      {service_account, %{name: "c", email: "c@example.com", assumeBindings: [%{userId: other.id}]}}
    ], do: assert %{"errors" => [%{"message" => @sudo_error}]} = gql(query, %{attrs: attrs}, "Bearer #{jwt}")

    refute gql(update, %{id: other.id, attrs: %{name: "renamed"}}, "Bearer #{jwt}")["errors"]
    refute gql(update, %{id: other.id, attrs: %{roles: %{admin: false}}}, "Bearer #{jwt}")["errors"]
    refute gql(update, admin, "Bearer #{jwt}", sudo)["errors"]
    assert refetch(other).roles.admin

    token = insert(:access_token, user: user)
    refute gql(update, admin, "Token #{token.token}")["errors"]
  end

  test "someone else's sudo mode doesn't count", %{jwt: jwt} do
    {:ok, other, _} = Guardian.encode_and_sign(insert(:user), %{}, token_type: Guardian.sudo_typ())
    assert %{"errors" => [%{"message" => @sudo_error}]} = gql(@create, %{}, "Bearer #{jwt}", other)
  end

  test "the rest api needs it too", %{jwt: jwt, sudo: sudo, sa: sa} do
    assert %{"error" => @sudo_error} = rest(sa, "Bearer #{jwt}") |> json_response(401)
    refute Console.Repo.exists?(AccessToken)
    assert %{"token" => "console-" <> _} = rest(sa, "Bearer #{jwt}", sudo) |> json_response(200)
  end

  test "an access token doesn't", %{user: user, sa: sa} do
    token = insert(:access_token, user: user)

    for query <- [@create, @for_sa, @old_for_sa],
      do: refute gql(query, %{id: sa.id}, "Token #{token.token}")["errors"]
    assert rest(sa, "Token #{token.token}") |> json_response(200)
  end

  test "nor does a jwt that isn't of a login", %{user: user} do
    {:ok, jwt, _} = Guardian.encode_and_sign(user)
    refute gql(@create, %{}, "Bearer #{jwt}")["errors"]
  end

  test "it isn't needed when unavailable or turned off", %{jwt: jwt} do
    put_conf(:access_token_sudo, false)
    refute gql(@create, %{}, "Bearer #{jwt}")["errors"]

    put_conf(:access_token_sudo, true)
    put_conf(:plural_login, false)
    refute gql(@create, %{}, "Bearer #{jwt}")["errors"]
  end

  test "websockets can't be used to get around it", %{jwt: jwt} do
    {:ok, socket} = connect(ConsoleWeb.UserSocket, %{"token" => "Bearer #{jwt}"}, connect_info: %{})
    {:ok, socket} = Absinthe.Phoenix.SubscriptionTest.join_absinthe(socket)
    ref = Absinthe.Phoenix.SubscriptionTest.push_doc(socket, @create)
    assert_reply ref, _, %{errors: [%{message: @sudo_error}]}, 5_000

    {:ok, _, socket} = ConsoleWeb.GraphqlWSSocket.handle_init(%{"token" => "Bearer #{jwt}"}, %Absinthe.GraphqlWS.Socket{
      absinthe: %{opts: [context: %{}]}, connect_info: %{}, endpoint: @endpoint, handler: nil, keepalive: 0, pubsub: nil
    })
    assert socket.absinthe.opts[:context].session_sudo
  end

  defp gql(query, variables, auth, sudo \\ nil) do
    request(auth, sudo)
    |> post("/gql", Jason.encode!(%{query: query, variables: variables}))
    |> json_response(200)
  end

  defp rest(sa, auth, sudo \\ nil),
    do: request(auth, sudo) |> post("/v1/api/serviceaccounts/#{sa.id}/token", Jason.encode!(%{expiry: "1h"}))

  defp request(auth, sudo) do
    conn =
      build_conn()
      |> put_req_header("content-type", "application/json")
      |> put_req_header("accept", "application/json")
      |> put_req_header("authorization", auth)
    if sudo, do: put_req_header(conn, Console.Sudo.header(), sudo), else: conn
  end

  defp put_conf(key, val) do
    prior = Application.fetch_env(:console, key)
    Application.put_env(:console, key, val)
    on_exit(fn ->
      case prior do
        {:ok, prior} -> Application.put_env(:console, key, prior)
        :error -> Application.delete_env(:console, key)
      end
    end)
  end
end
