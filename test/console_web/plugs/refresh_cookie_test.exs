defmodule ConsoleWeb.Plugs.RefreshCookieTest do
  use ConsoleWeb.ConnCase, async: true
  alias Console.Services.Users
  alias ConsoleWeb.Plugs.RefreshCookie

  @cookie RefreshCookie.cookie()
  @password "strongpassword"

  @sign_in """
    mutation SignIn($email: String!, $password: String!) {
      signIn(email: $email, password: $password) { id jwt refreshToken { token } }
    }
  """

  @refresh """
    query Refresh($token: String!) {
      refresh(token: $token) { id jwt refreshToken { token } }
    }
  """

  @link "mutation Link($key: String!) { loginLink(key: $key) { id refreshToken { token } } }"

  @logout "mutation { logout { id } }"

  setup do
    {:ok, user} = Users.create_user(%{name: "Some User", email: "refresh-cookie@example.com", password: @password})
    [user: user, token: user.refresh_token.plain_token]
  end

  describe "clients that don't opt in" do
    test "they still get and use refresh tokens in the body", %{conn: conn, user: user} do
      resp = gql(conn, @sign_in, %{email: user.email, password: @password})

      assert %{"refreshToken" => %{"token" => token}, "jwt" => _} = data(resp, "signIn")
      refute resp.resp_cookies[@cookie]

      resp = gql(conn, @refresh, %{token: token})

      assert %{"refreshToken" => %{"token" => rotated}, "jwt" => _} = data(resp, "refresh")
      assert rotated != token
      refute resp.resp_cookies[@cookie]
    end

    test "a cookie is never used without the header", %{conn: conn, token: token} do
      resp = conn |> put_req_cookie(@cookie, token) |> gql(@refresh, %{token: ""})

      assert %{"errors" => [_ | _]} = json_response(resp, 200)
      refute resp.resp_cookies[@cookie]
    end
  end

  describe "clients that opt in" do
    test "logging in moves the refresh token to an http only cookie", %{conn: conn, user: user} do
      resp = conn |> opt_in() |> gql(@sign_in, %{email: user.email, password: @password})

      assert %{"refreshToken" => nil, "jwt" => jwt} = data(resp, "signIn")
      {:ok, %{"exp" => exp, "iat" => iat}} = Console.Guardian.decode_and_verify(jwt)
      assert exp - iat == 15 * 60

      assert %{value: token, http_only: true, secure: true, same_site: "Strict", path: "/gql", max_age: max_age} =
               resp.resp_cookies[@cookie]
      assert max_age == 7 * 24 * 60 * 60
      assert Users.get_refresh_token(token).user_id == user.id
      refute resp.resp_body =~ token
    end

    test "page loads reuse the token in the cookie rather than each creating one", %{conn: conn, user: user, token: token} do
      age(token, minutes: -7)

      for _ <- 1..3 do
        resp = conn |> opt_in() |> put_req_cookie(@cookie, token) |> gql(@refresh, %{token: ""})

        assert %{"id" => id, "refreshToken" => nil, "jwt" => jwt} = data(resp, "refresh")
        assert id == user.id
        assert is_binary(jwt)
        refute resp.resp_cookies[@cookie]
      end

      assert [%{expires_at: nil}] = tokens(user)
    end

    test "renewing the jwt replaces the token and expires the old one", %{conn: conn, user: user, token: token} do
      age(token, minutes: -25)
      resp = conn |> opt_in() |> put_req_cookie(@cookie, token) |> gql(@refresh, %{token: ""})

      assert %{"id" => id, "refreshToken" => nil, "jwt" => _} = data(resp, "refresh")
      assert id == user.id
      %{value: rotated} = resp.resp_cookies[@cookie]
      assert rotated != token
      assert Users.get_refresh_token(token).expires_at
      refute Users.get_refresh_token(rotated).expires_at
    end

    test "windows racing to replace the same cookie can all refresh", %{conn: conn, token: token} do
      age(token, minutes: -25)
      rotated = for _ <- 1..3 do
        resp = conn |> opt_in() |> put_req_cookie(@cookie, token) |> gql(@refresh, %{token: ""})
        assert %{"jwt" => _} = data(resp, "refresh")
        resp.resp_cookies[@cookie].value
      end

      assert length(Enum.uniq(rotated)) == 3
      for t <- rotated, do: refute(Users.get_refresh_token(t).expires_at)
    end

    test "a token from before the cookie moves an existing session over", %{conn: conn, token: token} do
      resp = conn |> opt_in() |> gql(@refresh, %{token: token})

      assert %{"refreshToken" => nil, "jwt" => _} = data(resp, "refresh")
      assert Users.get_refresh_token(resp.resp_cookies[@cookie].value)
    end

    test "a refresh without any token, or with a bad one, fails and sets nothing", %{conn: conn} do
      for conn <- [opt_in(conn), conn |> opt_in() |> put_req_cookie(@cookie, "bogus")] do
        resp = gql(conn, @refresh, %{token: ""})
        assert %{"errors" => [_ | _]} = json_response(resp, 200)
        refute resp.resp_cookies[@cookie]
      end
    end

    test "logout revokes the token and deletes the cookie", %{conn: conn, user: user, token: token} do
      resp = conn |> opt_in() |> put_req_cookie(@cookie, token) |> add_auth_headers(user) |> gql(@logout)

      assert data(resp, "logout")["id"] == user.id
      assert %{max_age: 0, path: "/gql"} = resp.resp_cookies[@cookie]
      refute Users.get_refresh_token(token)
    end

    test "logout deletes the cookie even when the session is already gone", %{conn: conn, token: token} do
      resp = conn |> opt_in() |> put_req_cookie(@cookie, token) |> gql(@logout)

      assert %{"errors" => [_ | _]} = json_response(resp, 200)
      assert %{max_age: 0} = resp.resp_cookies[@cookie]
    end

    test "a login link replaces the cookie of whoever was logged in before", %{conn: conn, token: token} do
      link = Map.new(Console.conf(:login_link))
      user = insert(:user, email: link.email)

      resp = conn |> opt_in() |> put_req_cookie(@cookie, token) |> gql(@link, %{key: link.key})

      assert %{"id" => id, "refreshToken" => nil} = data(resp, "loginLink")
      assert id == user.id
      assert Users.get_refresh_token(resp.resp_cookies[@cookie].value).user_id == user.id
    end

    test "a login that comes without a refresh token drops a prior cookie", %{user: user, token: token} do
      res = %Absinthe.Resolution{value: %{user | refresh_token: nil}, context: %{refresh_cookie: %{token: token}}}

      assert %{context: %{refresh_cookie: %{write: :delete}}} = Console.Middleware.RefreshCookie.call(res, [])
    end

    test "other requests leave the cookie alone", %{conn: conn, user: user} do
      resp = conn |> opt_in() |> add_auth_headers(user) |> gql("query { me { id } }")

      assert data(resp, "me")["id"] == user.id
      refute resp.resp_cookies[@cookie]
    end
  end

  describe "a replaced token that comes back" do
    setup %{conn: conn, token: token} do
      age(token, minutes: -25)
      resp = from(conn, "8.8.4.4") |> refresh(token)
      [replacement: resp.resp_cookies[@cookie].value]
    end

    test "from another address ends the session for everyone", %{conn: conn, user: user, token: token, replacement: replacement} do
      {:ok, %{plain_token: other}} = Users.create_refresh_token(user)

      assert %{"errors" => [%{"message" => "could not fetch refresh token"}]} =
               from(conn, "1.1.1.1") |> refresh(token) |> json_response(200)
      assert %{"errors" => [_ | _]} = from(conn, "8.8.4.4") |> refresh(replacement) |> json_response(200)
      # the user's other sessions go on
      assert %{"jwt" => _} = from(conn, "1.1.1.1") |> refresh(other) |> data("refresh")
    end

    test "ends the session of its later replacements too", %{conn: conn, user: user, token: token, replacement: replacement} do
      age(replacement, minutes: -25)
      %{value: latest} = (from(conn, "8.8.4.4") |> refresh(replacement)).resp_cookies[@cookie]
      assert Users.get_refresh_token(latest)

      from(conn, "1.1.1.1") |> refresh(token)
      assert tokens(user) == []
    end

    test "from the same address or an internal one still works", %{conn: conn, token: token, replacement: replacement} do
      for ip <- ["8.8.4.4", "10.0.0.7"] do
        assert %{"jwt" => _} = from(conn, ip) |> refresh(token) |> data("refresh")
      end
      assert Users.get_refresh_token(replacement)
    end

    test "gets no more time", %{conn: conn, token: token} do
      expiry = Users.get_refresh_token(token).expires_at
      from(conn, "8.8.4.4") |> refresh(token)

      assert Users.get_refresh_token(token).expires_at == expiry
    end
  end

  test "a current token can move between addresses", %{conn: conn, token: token} do
    age(token, minutes: -25)
    %{value: next} = (from(conn, "8.8.4.4") |> refresh(token)).resp_cookies[@cookie]
    age(next, minutes: -25)

    assert %{"jwt" => _} = from(conn, "1.1.1.1") |> refresh(next) |> data("refresh")
  end

  defp from(conn, ip), do: %{conn | remote_ip: ip |> String.to_charlist() |> :inet.parse_address() |> elem(1)}

  defp refresh(conn, token), do: conn |> opt_in() |> put_req_cookie(@cookie, token) |> gql(@refresh, %{token: ""})

  defp tokens(user), do: Console.Schema.RefreshToken.for_user(user.id) |> Console.Repo.all()

  defp age(token, shift) do
    Users.get_refresh_token(token)
    |> Ecto.Changeset.change(inserted_at: Timex.shift(DateTime.utc_now(), shift))
    |> Console.Repo.update!()
  end

  defp opt_in(conn), do: put_req_header(conn, RefreshCookie.header(), "true")

  defp gql(conn, query, vars \\ %{}), do: json_post(conn, "/gql", %{query: query, variables: vars})

  defp data(conn, field), do: json_response(conn, 200)["data"][field]
end
