defmodule Core.GateTest do
  use Core.SchemaCase, async: true
  alias Core.Gate

  @old ~U[2020-01-01 00:00:00Z]

  defp password_user(attrs \\ []) do
    insert(:user, Keyword.merge([login_method: :password, email_confirmed: true, mfa_enabled: false], attrs))
  end

  describe "#state/2" do
    test "new password users must verify their email, then register mfa" do
      user = password_user(email_confirmed: false)
      assert Gate.state(user) == :verify_email

      assert Gate.state(%{user | email_confirmed: true}) == :setup_mfa
      assert Gate.state(%{user | email_confirmed: true, mfa_enabled: true}) == :ok
    end

    test "legacy password users are not forced to verify their email" do
      user = password_user(email_confirmed: false, inserted_at: @old)

      assert Gate.state(user) == :setup_mfa
    end

    test "legacy password users can be given until a deadline to register mfa" do
      user = password_user(inserted_at: @old)
      original = Application.get_env(:core, :auth_gate)
      on_exit(fn -> Application.put_env(:core, :auth_gate, original) end)

      Application.put_env(:core, :auth_gate, Keyword.put(original, :legacy_mfa_deadline, Timex.now() |> Timex.shift(days: 1)))
      assert Gate.state(user) == :ok

      # but brand new users never get the grace period
      assert Gate.state(password_user()) == :setup_mfa

      Application.put_env(:core, :auth_gate, Keyword.put(original, :legacy_mfa_deadline, Timex.now() |> Timex.shift(days: -1)))
      assert Gate.state(user) == :setup_mfa
    end

    test "provider logins are never gated by default" do
      for method <- [:google, :github, :sso] do
        user = insert(:user, login_method: method, email_confirmed: false, mfa_enabled: false)
        assert Gate.state(user) == :ok
      end
    end

    test "service accounts are never gated" do
      user = insert(:user, service_account: true, login_method: :password, email_confirmed: false, mfa_enabled: false)
      assert Gate.state(user) == :ok

      user = %{user | account: %{user.account | enforce_mfa: true}}
      assert Gate.state(user) == :ok
    end

    test "accounts can enforce mfa for everyone, whatever their login method" do
      account = insert(:account, enforce_mfa: true)
      user = insert(:user, login_method: :google, account: account, mfa_enabled: false)

      assert Gate.state(user) == :setup_mfa
      assert Gate.state(%{user | mfa_enabled: true}) == :ok
    end

    test "provider sessions of enforcing accounts must complete mfa when they hold a device" do
      account = insert(:account, enforce_mfa: true)
      user = insert(:user, login_method: :google, account: account, mfa_enabled: true)

      assert Gate.state(user, %{"mfa" => "pending"}) == :challenge_mfa
      assert Gate.state(user, %{}) == :ok
      assert Gate.challenge_session?(user)
      refute Gate.challenge_session?(%{user | account_id: nil, account: insert(:account)})
    end
  end

  describe "account enforcement" do
    test "takes effect immediately for cached sessions" do
      account = insert(:account)
      user = insert(:user, login_method: :google, account: account, mfa_enabled: false)
      admin = insert(:user, account: account, roles: %{admin: true})
      claims = %{"sub" => "user:#{user.id}"}

      assert {:ok, %{gate: :ok}} = Core.Guardian.resource_from_claims(claims)

      {:ok, _} = Core.Services.Accounts.update_account(%{enforce_mfa: true}, admin)

      assert {:ok, %{gate: :setup_mfa}} = Core.Guardian.resource_from_claims(claims)
    end
  end
end
