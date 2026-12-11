defmodule GraphQl.MfaMutationsTest do
  use Core.SchemaCase, async: true
  import GraphQl.TestHelpers
  alias Core.Services.{Users, Mfa}
  alias Core.Schema.{User, RefreshToken}
  alias GraphQl.Resolvers.User, as: UserResolver

  @password "super strong password"
  @origin %{origin: "https://app.plural.sh"}

  defp signup() do
    {:ok, user} = Users.create_user(%{name: "Some User", email: "mfa-#{System.unique_integer([:positive])}@plural.sh", password: @password})
    user
  end

  defp gated(user, gate), do: %{user | gate: gate}

  defp totp(user) do
    {:ok, %{device: device, secret: secret}} = Mfa.create_totp(%{}, user)
    secret = Base.decode32!(secret, padding: false)
    {:ok, _} = Mfa.confirm_totp(device.id, NimbleTOTP.verification_code(secret), user)
    Core.Repo.update_all(Core.Schema.MfaDevice, set: [last_used_at: Timex.shift(Timex.now(), minutes: -5)])
    secret
  end

  @token "mutation { createToken { id } }"

  describe "the api gate" do
    test "unrestricted sessions are unaffected" do
      user = insert(:user)

      {:ok, %{data: %{"createToken" => %{"id" => id}}} = res} = run_query(@token, %{}, %{current_user: user})
      assert id
      refute res[:errors]
    end

    for gate <- [:verify_email, :setup_mfa, :challenge_mfa] do
      test "#{gate} sessions can only resolve the allow listed fields" do
        user = gated(insert(:user), unquote(gate))

        {:ok, %{data: data, errors: [%{message: msg}]}} = run_query(@token, %{}, %{current_user: user})
        assert is_nil(data["createToken"])
        assert msg =~ "before using the api"

        {:ok, %{data: %{"me" => me}}} = run_query("query { me { id gate } }", %{}, %{current_user: user})
        assert me["id"] == user.id
        assert me["gate"] == unquote(gate) |> to_string() |> String.upcase()
      end

      test "#{gate} sessions cannot subscribe or run queries" do
        user = gated(insert(:user), unquote(gate))

        {:ok, %{errors: [%{message: msg}]}} = run_query("query { users(first: 1) { edges { node { id } } } }", %{}, %{current_user: user})
        assert msg =~ "before using the api"
      end
    end

    test "gated sessions can still run introspection" do
      user = gated(insert(:user), :verify_email)

      {:ok, %{data: %{"__typename" => _}} = res} = run_query("query { __typename }", %{}, %{current_user: user})
      refute res[:errors]
    end

    test "gated sessions can still use the login entry points" do
      user = gated(insert(:user), :verify_email)

      {:ok, res} = run_query("""
        query { configuration { stripeConnectId } }
      """, %{}, %{current_user: user})
      refute res[:errors]
    end

    test "email verification sessions can resend the email" do
      user = gated(signup(), :verify_email)

      {:ok, %{data: %{"resendEmailVerification" => true}}} =
        run_query("mutation { resendEmailVerification }", %{}, %{current_user: user})

      assert Core.Schema.ResetToken.for_email(user.email) |> Core.Schema.ResetToken.for_type(:email) |> Core.Repo.exists?()
    end

    test "only email verification sessions can resend verification" do
      user = gated(signup(), :setup_mfa)

      {:ok, %{errors: [_ | _]}} = run_query("mutation { resendEmailVerification }", %{}, %{current_user: user})
    end

    test "mfa setup is only available to sessions that need it, or are unrestricted" do
      user = signup()
      query = "mutation { createTotpDevice { secret uri device { id type } } }"

      {:ok, %{errors: [_ | _]}} = run_query(query, %{}, %{current_user: gated(user, :verify_email)})

      {:ok, %{data: %{"createTotpDevice" => enrollment}}} = run_query(query, %{}, %{current_user: gated(user, :setup_mfa)})
      assert enrollment["device"]["type"] == "TOTP"
      assert enrollment["uri"] =~ "otpauth://"
    end
  end

  describe "mfa registration" do
    test "a user can register an authenticator app" do
      user = gated(signup(), :setup_mfa)

      {:ok, %{data: %{"createTotpDevice" => %{"secret" => secret, "device" => %{"id" => id}}}}} =
        run_query("mutation { createTotpDevice(name: \"phone\") { secret device { id } } }", %{}, %{current_user: user})

      code = NimbleTOTP.verification_code(Base.decode32!(secret, padding: false))
      {:ok, %{data: %{"confirmTotpDevice" => device}}} = run_query("""
        mutation Confirm($id: ID!, $code: String!) {
          confirmTotpDevice(id: $id, code: $code) { id name }
        }
      """, %{"id" => id, "code" => code}, %{current_user: user})

      assert device["name"] == "phone"

      {:ok, %{data: %{"me" => me}}} = run_query("query { me { mfaEnabled mfaDevices { id } } }", %{}, %{current_user: Core.Repo.get!(User, user.id)})
      assert me["mfaEnabled"]
      assert [%{"id" => ^id}] = me["mfaDevices"]
    end

    test "mfa state is only visible to the user themselves" do
      user = signup()
      totp(user)
      other = insert(:user, account: Core.Repo.preload(user, [:account]).account)

      {:ok, %{data: %{"user" => found}}} = run_query("""
        query User($id: ID!) { user(id: $id) { id mfaEnabled mfaDevices { id } } }
      """, %{"id" => user.id}, %{current_user: other})

      refute found["mfaEnabled"]
      refute found["mfaDevices"]
    end
  end

  describe "startLogin / completeLogin" do
    @start """
      mutation Start($email: String!, $password: String!, $captcha: String!) {
        startLogin(email: $email, password: $password, captcha: $captcha) {
          id
          webauthn
          devices { id type name }
        }
      }
    """
    @complete """
      mutation Complete($id: ID!, $proof: MfaProofAttributes) {
        completeLogin(challengeId: $id, proof: $proof) { id jwt refreshToken { token } }
      }
    """

    defp start(user, password \\ @password) do
      run_query(@start, %{"email" => user.email, "password" => password, "captcha" => "valid_response"}, @origin)
    end

    test "users with an authenticator app log in in two steps" do
      user = signup()
      secret = totp(user)

      {:ok, %{data: %{"startLogin" => challenge}}} = start(user)
      assert [%{"type" => "TOTP"}] = challenge["devices"]

      {:ok, %{errors: [_ | _]}} = run_query(@complete, %{"id" => challenge["id"], "proof" => %{"code" => "000000"}}, @origin)

      {:ok, %{data: %{"completeLogin" => login}}} =
        run_query(@complete, %{"id" => challenge["id"], "proof" => %{"code" => NimbleTOTP.verification_code(secret)}}, @origin)

      assert login["id"] == user.id
      assert login["jwt"]
      assert login["refreshToken"]["token"]
    end

    test "users without mfa get an empty challenge" do
      user = signup()

      {:ok, %{data: %{"startLogin" => %{"id" => id, "devices" => [], "webauthn" => nil}}}} = start(user)
      {:ok, %{data: %{"completeLogin" => %{"jwt" => jwt}}}} = run_query(@complete, %{"id" => id}, @origin)
      assert jwt
    end

    test "nothing is revealed without the right password" do
      user = signup()
      totp(user)

      {:ok, %{data: data, errors: [%{message: msg}]}} = start(user, "wrong password!")
      assert is_nil(data["startLogin"])
      assert msg == "invalid password"

      {:ok, %{errors: [%{message: ^msg}]}} = start(%{user | email: "nobody@plural.sh"})
    end

    test "start login validates captchas" do
      user = signup()

      {:ok, %{errors: [%{message: msg}]}} =
        run_query(@start, %{"email" => user.email, "password" => @password, "captcha" => "invalid_response"}, @origin)

      assert msg =~ "captcha"
    end

    test "the single step login refuses users with mfa" do
      user = signup()
      totp(user)

      {:ok, %{errors: [%{message: msg}]}} = run_query("""
        mutation Login($email: String!, $password: String!, $captcha: String!) {
          login(email: $email, password: $password, captcha: $captcha) { id jwt }
        }
      """, %{"email" => user.email, "password" => @password, "captcha" => "valid_response"}, @origin)

      assert msg =~ "mfa"
    end
  end

  describe "provider sessions on accounts that enforce mfa" do
    test "get a restricted jwt which can be upgraded with the second factor" do
      account = insert(:account, enforce_mfa: true)
      user = insert(:user, login_method: :google, account: account, mfa_enabled: false)
      secret = totp(user)

      {:ok, %User{jwt: jwt, refresh_token: nil}} = UserResolver.with_jwt({:ok, Core.Repo.get!(User, user.id)}, provider: true)
      refute Core.Repo.exists?(RefreshToken.for_user(user.id))

      {:ok, restricted, _} = Core.Guardian.resource_from_token(jwt)
      assert restricted.gate == :challenge_mfa

      {:ok, %{data: %{"mfaChallenge" => %{"id" => id}}}} =
        run_query("query { mfaChallenge { id } }", %{}, %{current_user: restricted})

      {:ok, %{data: %{"completeLogin" => %{"jwt" => full}}}} =
        run_query(@complete, %{"id" => id, "proof" => %{"code" => NimbleTOTP.verification_code(secret)}}, @origin)

      {:ok, session, _} = Core.Guardian.resource_from_token(full)
      assert session.gate == :ok
    end

    for method <- [:google, :github, :sso] do
      test "#{method} users without a device are forced through setup on their next sign in" do
        account = insert(:account, enforce_mfa: true)
        user = insert(:user, login_method: unquote(method), account: account, mfa_enabled: false)

        {:ok, %User{jwt: jwt}} = UserResolver.with_jwt({:ok, user}, provider: true)
        {:ok, session, _} = Core.Guardian.resource_from_token(jwt)
        assert session.gate == :setup_mfa

        # the session can only fetch itself and enroll, nothing else
        {:ok, %{errors: [_ | _]}} = run_query(@token, %{}, %{current_user: session})
        {:ok, %{data: %{"me" => %{"gate" => "SETUP_MFA"}}}} = run_query("query { me { gate } }", %{}, %{current_user: session})
        {:ok, %{data: %{"createTotpDevice" => %{"secret" => secret, "device" => %{"id" => id}}}}} =
          run_query("mutation { createTotpDevice { secret device { id } } }", %{}, %{current_user: session})

        code = NimbleTOTP.verification_code(Base.decode32!(secret, padding: false))
        {:ok, %{data: %{"confirmTotpDevice" => %{"id" => ^id}}}} =
          run_query("mutation C($id: ID!, $code: String!) { confirmTotpDevice(id: $id, code: $code) { id } }", %{"id" => id, "code" => code}, %{current_user: session})

        # once registered the session is unrestricted, and the next sign in asks for the device
        Core.Cache.delete({:login, user.id})
        {:ok, again, _} = Core.Guardian.resource_from_token(jwt)
        assert again.gate == :ok

        {:ok, %User{jwt: next}} = UserResolver.with_jwt({:ok, Core.Repo.get!(User, user.id)}, provider: true)
        {:ok, challenged, _} = Core.Guardian.resource_from_token(next)
        assert challenged.gate == :challenge_mfa
      end
    end

    test "passwordless logins are restricted the same way" do
      account = insert(:account, enforce_mfa: true)
      user = insert(:user, login_method: :passwordless, account: account, mfa_enabled: true)
      login = insert(:passwordless_login, user: user)

      {:ok, %{data: %{"passwordlessLogin" => %{"jwt" => jwt}}}} =
        run_query("mutation Login($token: String!) { passwordlessLogin(token: $token) { jwt } }", %{"token" => login.token}, @origin)

      {:ok, session, _} = Core.Guardian.resource_from_token(jwt)
      assert session.gate == :challenge_mfa
    end

    test "are unaffected when the account does not enforce mfa" do
      user = insert(:user, login_method: :google, mfa_enabled: true)

      {:ok, %User{jwt: jwt}} = UserResolver.with_jwt({:ok, user}, provider: true)

      {:ok, session, _} = Core.Guardian.resource_from_token(jwt)
      assert session.gate == :ok
      assert Core.Repo.exists?(RefreshToken.for_user(user.id))
    end
  end
end
