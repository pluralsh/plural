defmodule Core.Services.MfaTest do
  use Core.SchemaCase, async: true
  alias Core.Services.{Mfa, Users}
  alias Core.Schema.{MfaDevice, MfaChallenge, User}
  alias Core.Test.Webauthn

  @password "verystrongpassword"

  defp signup() do
    {:ok, user} = Users.create_user(%{name: "some user", email: "mfa-#{System.unique_integer([:positive])}@example.com", password: @password})
    user
  end

  defp enroll_totp(user) do
    {:ok, %{device: device, secret: secret}} = Mfa.create_totp(%{name: "phone"}, user)
    code = NimbleTOTP.verification_code(Base.decode32!(secret, padding: false))
    {:ok, device} = Mfa.confirm_totp(device.id, code, user)
    {device, Base.decode32!(secret, padding: false)}
  end

  describe "totp registration" do
    test "a device only counts once confirmed with a valid code" do
      user = signup()
      {:ok, %{device: device, secret: secret, uri: uri}} = Mfa.create_totp(%{name: "phone"}, user)

      assert uri =~ "otpauth://totp/"
      assert uri =~ secret
      refute device.confirmed
      assert Mfa.list_devices(user) == []
      refute Core.Repo.get!(User, user.id).mfa_enabled

      {:error, _} = Mfa.confirm_totp(device.id, "000000", user)
      refute Core.Repo.get!(User, user.id).mfa_enabled

      code = NimbleTOTP.verification_code(Base.decode32!(secret, padding: false))
      {:ok, confirmed} = Mfa.confirm_totp(device.id, code, user)

      assert confirmed.confirmed
      assert [%{id: id}] = Mfa.list_devices(user)
      assert id == device.id
      assert Core.Repo.get!(User, user.id).mfa_enabled
    end

    test "secrets are not stored in plaintext" do
      user = signup()
      {:ok, %{device: device, secret: secret}} = Mfa.create_totp(%{}, user)

      %{rows: [[raw]]} = Ecto.Adapters.SQL.query!(Core.Repo, "SELECT secret FROM mfa_devices WHERE id = $1", [Ecto.UUID.dump!(device.id)])
      refute raw =~ secret
    end

    test "users cannot confirm each other's devices" do
      user = signup()
      {:ok, %{device: device, secret: secret}} = Mfa.create_totp(%{}, user)
      code = NimbleTOTP.verification_code(Base.decode32!(secret, padding: false))

      {:error, _} = Mfa.confirm_totp(device.id, code, signup())
    end
  end

  describe "#start_login/2 and #complete_login/2" do
    test "users without mfa complete the login without a proof" do
      user = signup()

      {:ok, %{id: id, devices: [], webauthn: nil}} = Mfa.start_login(user.email, @password)
      {:ok, logged_in} = Mfa.complete_login(id, nil)

      assert logged_in.id == user.id
      {:error, _} = Mfa.complete_login(id, nil)
    end

    test "a bad password reveals nothing about the account" do
      user = signup()
      enroll_totp(user)

      {:error, "invalid password"} = Mfa.start_login(user.email, "wrongpassword")
      {:error, "invalid password"} = Mfa.start_login("nobody@example.com", "wrongpassword")
    end

    test "users with a totp device must provide a valid code" do
      user = signup()
      {device, secret} = enroll_totp(user)

      {:ok, %{id: id, devices: [d]}} = Mfa.start_login(user.email, @password)
      assert d.id == device.id

      {:error, _} = Mfa.complete_login(id, nil)
      {:error, _} = Mfa.complete_login(id, %{code: "000000"})

      # the code used to confirm the device can't be replayed, so move to the previous time step
      code = NimbleTOTP.verification_code(secret, time: System.os_time(:second) - 60)
      {:error, _} = Mfa.complete_login(id, %{code: code})

      Core.Repo.update_all(MfaDevice, set: [last_used_at: Timex.shift(Timex.now(), minutes: -5)])
      {:ok, logged_in} = Mfa.complete_login(id, %{code: NimbleTOTP.verification_code(secret)})
      assert logged_in.id == user.id

      # challenges are single use
      {:error, _} = Mfa.complete_login(id, %{code: NimbleTOTP.verification_code(secret)})
    end

    test "totp codes cannot be replayed" do
      user = signup()
      {_, secret} = enroll_totp(user)
      Core.Repo.update_all(MfaDevice, set: [last_used_at: Timex.shift(Timex.now(), minutes: -5)])
      code = NimbleTOTP.verification_code(secret)

      {:ok, %{id: first}} = Mfa.start_login(user.email, @password)
      {:ok, _} = Mfa.complete_login(first, %{code: code})

      {:ok, %{id: second}} = Mfa.start_login(user.email, @password)
      {:error, _} = Mfa.complete_login(second, %{code: code})
    end

    test "challenges are burned after too many failures" do
      user = signup()
      {_, secret} = enroll_totp(user)
      Core.Repo.update_all(MfaDevice, set: [last_used_at: Timex.shift(Timex.now(), minutes: -5)])
      {:ok, %{id: id}} = Mfa.start_login(user.email, @password)

      for _ <- 1..MfaChallenge.max_attempts(), do: {:error, _} = Mfa.complete_login(id, %{code: "000000"})

      {:error, msg} = Mfa.complete_login(id, %{code: NimbleTOTP.verification_code(secret)})
      assert msg =~ "too many"
      refute Core.Repo.get(MfaChallenge, id)
    end

    test "expired challenges are rejected" do
      user = signup()
      {:ok, %{id: id}} = Mfa.start_login(user.email, @password)
      expire(id)

      {:error, _} = Mfa.complete_login(id, nil)
    end

    test "challenges can't be completed with a made up id" do
      {:error, _} = Mfa.complete_login("not-a-uuid", nil)
      {:error, _} = Mfa.complete_login(Ecto.UUID.generate(), nil)
    end

    test "other login methods are rejected" do
      user = insert(:user, login_method: :google, mfa_enabled: false)

      {:error, _} = Mfa.start_login(user.email, @password)
    end
  end

  describe "webauthn" do
    test "can register a security key and log in with it" do
      user = signup()
      key = Webauthn.new()

      {:ok, reg} = Mfa.begin_webauthn(user)
      {:ok, device} = Mfa.finish_webauthn(Webauthn.register(key, reg), user)

      assert device.type == :webauthn
      assert device.credential_id == key.cred_id
      assert Core.Repo.get!(User, user.id).mfa_enabled

      {:ok, %{id: id, devices: [%{id: did}], webauthn: options}} = Mfa.start_login(user.email, @password)
      assert did == device.id
      assert %{"allowCredentials" => [%{"id" => _}]} = Jason.decode!(options)

      {proof, key} = Webauthn.assert(key, options)
      {:ok, logged_in} = Mfa.complete_login(id, proof)
      assert logged_in.id == user.id
      assert Core.Repo.get!(MfaDevice, device.id).sign_count == 1

      # a cloned authenticator replaying an old counter is refused
      {:ok, %{id: id, webauthn: options}} = Mfa.start_login(user.email, @password)
      {proof, _} = Webauthn.assert(%{key | sign_count: 0}, options)
      {:error, _} = Mfa.complete_login(id, proof)
    end

    test "registration responses are bound to the challenge" do
      user = signup()
      key = Webauthn.new()
      {:ok, reg} = Mfa.begin_webauthn(user)
      {:ok, other} = Mfa.begin_webauthn(user)

      attrs = Webauthn.register(key, other) |> Map.put(:challenge_id, reg.id)
      {:error, _} = Mfa.finish_webauthn(attrs, user)

      # and to the user that started them
      {:error, _} = Mfa.finish_webauthn(Webauthn.register(key, reg), signup())
      refute Core.Repo.get!(User, user.id).mfa_enabled
    end

    test "assertions from an unregistered key are rejected" do
      user = signup()
      {:ok, reg} = Mfa.begin_webauthn(user)
      {:ok, _} = Mfa.finish_webauthn(Webauthn.register(Webauthn.new(), reg), user)

      {:ok, %{id: id, webauthn: options}} = Mfa.start_login(user.email, @password)
      {proof, _} = Webauthn.assert(Webauthn.new(), options)

      {:error, _} = Mfa.complete_login(id, proof)
    end
  end

  describe "#delete_device/2" do
    test "users can remove devices, but not their last when mfa is required" do
      user = signup()
      {first, _} = enroll_totp(user)
      {second, _} = enroll_totp(user)

      {:ok, _} = Mfa.delete_device(first.id, user)
      {:error, _} = Mfa.delete_device(second.id, user)
      assert Core.Repo.get!(User, user.id).mfa_enabled
    end

    test "users not required to hold mfa can remove every device" do
      user = insert(:user, login_method: :google, mfa_enabled: false)
      {device, _} = enroll_totp(user)

      {:ok, _} = Mfa.delete_device(device.id, user)
      refute Core.Repo.get!(User, user.id).mfa_enabled
    end

    test "users can't delete each other's devices" do
      {device, _} = enroll_totp(signup())

      {:error, _} = Mfa.delete_device(device.id, signup())
    end
  end

  describe "#begin_challenge/1" do
    test "provider sessions can open a challenge" do
      user = insert(:user, login_method: :google, mfa_enabled: false)
      {_, secret} = enroll_totp(user)
      Core.Repo.update_all(MfaDevice, set: [last_used_at: Timex.shift(Timex.now(), minutes: -5)])

      {:ok, %{id: id, devices: [_]}} = Mfa.begin_challenge(user)
      {:ok, %{id: uid}} = Mfa.complete_login(id, %{code: NimbleTOTP.verification_code(secret)})
      assert uid == user.id
    end
  end

  defp expire(id) do
    old = Timex.now() |> Timex.shift(minutes: -30)
    Core.Repo.update_all(MfaChallenge.for_type(:login) |> Ecto.Query.where([c], c.id == ^id), set: [inserted_at: old])
  end
end
