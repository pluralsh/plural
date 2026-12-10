defmodule ApiWeb.UserControllerTest do
  use ApiWeb.ConnCase, async: true
  alias Core.Services.Users

  describe "#signup" do
    test "It will create a new user", %{conn: conn} do
      path = Routes.user_path(conn, :create)

      result =
        conn
        |> post(path, %{email: "someone@example.com", name: "Some User", password: "verystrongpwd"})
        |> assert_header("authorization", &valid_bearer_token/1)
        |> json_response(200)

      assert result["email"] == "someone@example.com"
      refute result["password"]
    end

    test "It will not create users on sso-enabled domains", %{conn: conn} do
      insert(:domain_mapping, domain: "example.com", enable_sso: true, workos_connection_id: "conn_id")
      path = Routes.user_path(conn, :create)

      conn = post(conn, path, %{email: "someone@example.com", name: "Some User", password: "verystrongpwd"})

      assert conn.status >= 400
      assert get_resp_header(conn, "authorization") == []
      refute Users.get_user_by_email("someone@example.com")
    end

    test "It will not grant admin roles", %{conn: conn} do
      account = insert(:account)
      insert(:domain_mapping, account: account, domain: "example.com")
      path = Routes.user_path(conn, :create)

      result =
        conn
        |> post(path, %{email: "someone@example.com", name: "Some User", password: "verystrongpwd", roles: %{admin: true}})
        |> json_response(200)

      user = Users.get_user!(result["id"])
      assert user.account_id == account.id
      refute user.roles && user.roles.admin
    end
  end

  describe "#login" do
    test "A user can log in", %{conn: conn} do
      path = Routes.user_path(conn, :login)
      {:ok, _} = Core.Services.Users.create_user(%{
        email: "someone@example.com",
        name: "Some User",
        password: "verystrongpwd"
      })

      result =
        conn
        |> post(path, %{email: "someone@example.com", password: "verystrongpwd"})
        |> assert_header("authorization", &valid_bearer_token/1)
        |> json_response(200)

      assert result["email"] == "someone@example.com"
      refute result["password"]
    end

    test "Users on sso-enabled domains cannot log in by password", %{conn: conn} do
      path = Routes.user_path(conn, :login)
      {:ok, _} = Core.Services.Users.create_user(%{
        email: "someone@example.com",
        name: "Some User",
        password: "verystrongpwd"
      })
      insert(:domain_mapping, domain: "example.com", enable_sso: true, workos_connection_id: "conn_id")

      conn = post(conn, path, %{email: "someone@example.com", password: "verystrongpwd"})

      assert conn.status >= 400
      assert get_resp_header(conn, "authorization") == []
    end
  end

  describe "#create_publisher" do
    test "Users can create publishers", %{conn: conn} do
      user = insert(:user)
      path = Routes.user_path(conn, :create_publisher)

      result =
        conn
        |> authorized(user)
        |> post(path, %{"name" => "Publisher"})
        |> json_response(200)

      assert result["name"] == "Publisher"
      assert result["owner_id"] == user.id
    end
  end

  describe "#me" do
    test "scoped persisted tokens are rejected outside the graphql api", %{conn: conn} do
      user = insert(:user)
      {:ok, token} = Users.create_persisted_token(%{scopes: [%{api: "cluster.ping"}]}, user)
      path = Routes.user_path(conn, :me)

      conn
      |> Plug.Conn.put_req_header("authorization", "Bearer #{token.plain_token}")
      |> get(path)
      |> json_response(403)
    end

    test "It can authorize with persisted tokens", %{conn: conn} do
      user = insert(:user)
      {:ok, token} = Users.create_persisted_token(user)
      path = Routes.user_path(conn, :me)

      conn
      |> Plug.Conn.put_req_header("authorization", "Bearer #{token.plain_token}")
      |> get(path)
      |> json_response(200)

      assert_receive {:event, %Core.PubSub.AccessTokenUsage{item: found}}

      assert found.id == token.id
    end
  end

  defp valid_bearer_token("Bearer " <> token) do
    case Core.Guardian.decode_and_verify(token) do
      {:ok, _} -> true
      _ -> false
    end
  end
end
