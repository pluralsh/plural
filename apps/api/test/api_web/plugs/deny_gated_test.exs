defmodule ApiWeb.Plugs.DenyGatedTest do
  use ApiWeb.ConnCase, async: true

  describe "rest routes" do
    test "fully set up sessions pass", %{conn: conn} do
      user = insert(:user)

      conn |> authorized(user) |> get("/mart/me") |> json_response(200)
    end

    for {name, attrs} <- [unverified: [email_confirmed: false], no_mfa: [mfa_enabled: false]] do
      test "#{name} password sessions are refused", %{conn: conn} do
        user = insert(:user, [login_method: :password] ++ unquote(attrs))

        conn |> authorized(user) |> get("/mart/me") |> json_response(403)
      end
    end

    test "persisted access tokens are never gated", %{conn: conn} do
      user = insert(:user, email_confirmed: false, mfa_enabled: false)
      token = insert(:persisted_token, user: user)

      conn
      |> put_req_header("authorization", "Bearer #{token.token}")
      |> get("/mart/me")
      |> json_response(200)
    end
  end

  describe "graphql" do
    test "gated sessions can only fetch themselves", %{conn: conn} do
      user = insert(:user, email_confirmed: false)

      %{"data" => %{"me" => %{"id" => id, "gate" => "VERIFY_EMAIL"}}} =
        conn |> authorized(user) |> post("/gql", %{query: "query { me { id gate } }"}) |> json_response(200)
      assert id == user.id

      %{"errors" => [%{"message" => msg}]} =
        conn |> authorized(user) |> post("/gql", %{query: "mutation { createToken { id } }"}) |> json_response(200)
      assert msg =~ "verify your email"
    end
  end
end
