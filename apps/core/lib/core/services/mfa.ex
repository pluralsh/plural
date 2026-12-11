defmodule Core.Services.Mfa do
  @moduledoc """
  Registration and verification of second factors: totp authenticator apps and webauthn credentials (security keys,
  passkeys).  What those factors are required *for* is decided by `Core.Gate`.

  A login is a two step ceremony, `start_login/2` which checks the password and opens a challenge, then
  `complete_login/2` which verifies the factor against that challenge.  Neither reveals anything about a user's devices
  until the password has been verified.
  """
  use Core.Services.Base
  import Ecto.Query, warn: false
  alias Core.Gate
  alias Core.Services.{Users, Accounts}
  alias Core.PubSub
  alias Core.Schema.{User, MfaDevice, MfaChallenge}

  @type error :: {:error, term}
  @type device_resp :: {:ok, MfaDevice.t} | error
  @type login_challenge :: %{
    id: binary,
    devices: [MfaDevice.t],
    webauthn: binary | nil
  }

  @issuer "Plural"
  @totp_period 30

  @spec list_devices(User.t) :: [MfaDevice.t]
  def list_devices(%User{id: id}) do
    MfaDevice.for_user(id)
    |> MfaDevice.confirmed()
    |> MfaDevice.ordered()
    |> Core.Repo.all()
  end

  @spec get_device!(binary) :: MfaDevice.t
  def get_device!(id), do: Core.Repo.get!(MfaDevice, id)

  # ------------------------------------------------------------------------------------------------------------
  # registration
  # ------------------------------------------------------------------------------------------------------------

  @doc """
  Starts enrolling an authenticator app.  The device does not count until `confirm_totp/3` proves the user can generate
  codes from it.
  """
  @spec create_totp(map, User.t) :: {:ok, %{device: MfaDevice.t, secret: binary, uri: binary}} | error
  def create_totp(attrs, %User{id: id} = user) do
    secret = NimbleTOTP.secret()

    %MfaDevice{user_id: id}
    |> MfaDevice.changeset(%{type: :totp, name: attrs[:name] || "Authenticator app", secret: Base.encode32(secret, padding: false)})
    |> Core.Repo.insert()
    |> when_ok(fn device ->
      {:ok, %{device: device, secret: Base.encode32(secret, padding: false), uri: totp_uri(user, secret)}}
    end)
  end

  @doc "Confirms a pending authenticator app with a code it generated, enabling mfa for the user"
  @spec confirm_totp(binary, binary, User.t) :: device_resp
  def confirm_totp(id, code, %User{id: user_id} = user) do
    start_transaction()
    |> add_operation(:lock, fn _ -> lock_user(user) end)
    |> add_operation(:device, fn _ ->
      case Core.Repo.get_by(MfaDevice.for_user(user_id), id: id, type: :totp, confirmed: false) do
        %MfaDevice{} = device -> {:ok, device}
        _ -> {:error, "no pending authenticator found"}
      end
    end)
    |> add_operation(:valid, fn %{device: device} ->
      with {:ok, _} <- verify_totp(device, code), do: {:ok, device}
    end)
    |> add_operation(:confirm, fn %{device: device} ->
      device
      |> MfaDevice.changeset(%{confirmed: true, last_used_at: Timex.now()})
      |> Core.Repo.update()
    end)
    |> add_operation(:user, fn _ -> sync_enabled(user) end)
    |> execute(extract: :confirm)
    |> notify_user(user)
  end

  @doc """
  Starts a webauthn registration, returning the challenge id to hand back to `finish_webauthn/2` along with the json
  creation options for `navigator.credentials.create`.
  """
  @spec begin_webauthn(User.t) :: {:ok, %{id: binary, options: binary}} | error
  def begin_webauthn(%User{id: id, email: email, name: name} = user) do
    challenge = Wax.new_registration_challenge(wax_opts())

    with {:ok, record} <- create_challenge(user, :webauthn_registration, challenge) do
      {:ok, %{id: record.id, options: Jason.encode!(%{
        challenge: b64(challenge.bytes),
        rp: %{id: challenge.rp_id, name: @issuer},
        user: %{id: b64(Ecto.UUID.dump!(id)), name: email, displayName: name || email},
        pubKeyCredParams: [%{type: "public-key", alg: -7}, %{type: "public-key", alg: -257}],
        timeout: challenge.timeout * 1000,
        attestation: challenge.attestation,
        excludeCredentials: Enum.map(list_devices(user), &credential_descriptor/1) |> Enum.filter(& &1),
        authenticatorSelection: %{userVerification: challenge.user_verification}
      })}}
    end
  end

  @doc "Verifies the response to `begin_webauthn/1` and stores the new credential"
  @spec finish_webauthn(map, User.t) :: device_resp
  def finish_webauthn(%{challenge_id: id, attestation_object: att, client_data_json: client_data} = attrs, %User{} = user) do
    start_transaction()
    |> add_operation(:lock, fn _ -> lock_user(user) end)
    |> add_operation(:challenge, fn _ -> fetch_challenge(id, :webauthn_registration, user) end)
    |> add_operation(:credential, fn %{challenge: challenge} ->
      with {:ok, att} <- b64d(att),
           {:ok, client_data} <- b64d(client_data),
           {:ok, {data, _}} <- Wax.register(att, client_data, MfaChallenge.get_state(challenge)) do
        {:ok, data}
      else
        {:error, %{__exception__: true} = e} -> {:error, "webauthn registration failed: #{Exception.message(e)}"}
        _ -> {:error, "webauthn registration failed"}
      end
    end)
    |> add_operation(:device, fn %{credential: %{attested_credential_data: cred} = data} ->
      %MfaDevice{user_id: user.id}
      |> MfaDevice.changeset(%{
        type: :webauthn,
        name: attrs[:name] || "Security key",
        credential_id: cred.credential_id,
        public_key: :erlang.term_to_binary(cred.credential_public_key),
        sign_count: data.sign_count,
        confirmed: true,
        last_used_at: Timex.now()
      })
      |> Core.Repo.insert()
    end)
    |> add_operation(:consume, fn %{challenge: challenge} -> Core.Repo.delete(challenge) end)
    |> add_operation(:user, fn _ -> sync_enabled(user) end)
    |> execute(extract: :device)
    |> notify_user(user)
  end

  @doc """
  Removes a device.  Users who are required to hold a device can't remove their last one, otherwise they'd just be
  sent straight back through setup.
  """
  @spec delete_device(binary, User.t) :: device_resp
  def delete_device(id, %User{id: user_id} = user) do
    start_transaction()
    |> add_operation(:lock, fn _ -> lock_user(user) end)
    |> add_operation(:device, fn _ ->
      case Core.Repo.get_by(MfaDevice, id: id, user_id: user_id) do
        %MfaDevice{} = device -> {:ok, device}
        _ -> {:error, "device not found"}
      end
    end)
    |> add_operation(:allowed, fn %{device: device} ->
      remaining = MfaDevice.for_user(user_id) |> MfaDevice.confirmed() |> Core.Repo.all() |> Enum.reject(& &1.id == device.id)
      case {device.confirmed, remaining, Gate.mfa_required?(Core.Repo.preload(user, [:account]))} do
        {true, [], true} -> {:error, "you must keep at least one mfa device registered"}
        _ -> {:ok, device}
      end
    end)
    |> add_operation(:delete, fn %{device: device} -> Core.Repo.delete(device) end)
    |> add_operation(:user, fn _ -> sync_enabled(user) end)
    |> execute(extract: :delete)
    |> notify_user(user)
  end

  # serializes every change to a user's devices, so concurrent requests can't race the last-device check or `mfa_enabled`
  defp lock_user(%User{id: id}) do
    case Core.Repo.one(from(u in User, where: u.id == ^id, lock: "FOR UPDATE")) do
      %User{} = user -> {:ok, user}
      _ -> {:error, "user not found"}
    end
  end

  # keeps the denormalized flag the gate reads in step with the user's confirmed devices
  defp sync_enabled(%User{id: id}) do
    enabled? = MfaDevice.for_user(id) |> MfaDevice.confirmed() |> Core.Repo.exists?()

    Core.Repo.get!(User, id)
    |> Ecto.Changeset.change(%{mfa_enabled: enabled?})
    |> Core.Repo.update()
  end

  defp notify_user({:ok, _} = res, %User{id: id}) do
    handle_notify(PubSub.CacheUser, Core.Repo.get!(User, id))
    res
  end
  defp notify_user(error, _), do: error

  # ------------------------------------------------------------------------------------------------------------
  # login
  # ------------------------------------------------------------------------------------------------------------

  @doc """
  First step of a password login: validates the credentials and opens a challenge for the second factor.  Users
  without a registered device get an empty challenge, which `complete_login/2` honors without a proof.
  """
  @spec start_login(binary, binary) :: {:ok, login_challenge} | error
  def start_login(email, password) do
    with {:ok, user} <- Users.check_password(email, password),
      do: begin_challenge(user)
  end

  @doc """
  Opens a login challenge for an already identified user, eg a session that authenticated through a provider and still
  owes a second factor.
  """
  @spec begin_challenge(User.t) :: {:ok, login_challenge} | error
  def begin_challenge(%User{} = user) do
    devices = list_devices(user)
    webauthn = Enum.filter(devices, & &1.type == :webauthn)

    {state, options} = webauthn_assertion(webauthn)

    with {:ok, record} <- create_challenge(user, :login, state) do
      {:ok, %{id: record.id, devices: devices, webauthn: options}}
    end
  end

  @doc """
  Final step of a login, proves possession of a registered device.  The challenge is single use, and is burned
  after too many failed attempts.
  """
  @spec complete_login(binary, map | nil) :: {:ok, User.t} | error
  def complete_login(challenge_id, proof) do
    with {:ok, challenge} <- take_attempt(challenge_id) do
      # the row lock makes redeeming a challenge atomic, so one proof can only ever open one session
      Core.Repo.transaction(fn ->
        with {:ok, challenge} <- lock_challenge(challenge),
             %User{} = user <- Core.Repo.get(User, challenge.user_id),
             {:ok, user} <- verify(user, challenge, proof),
             :ok <- Accounts.allow_domain_login(user),
             {:ok, _} <- Core.Repo.delete(challenge) do
          user
        else
          nil -> Core.Repo.rollback("invalid mfa challenge")
          {:error, err} -> Core.Repo.rollback(err)
          err -> Core.Repo.rollback(err)
        end
      end)
    end
  end

  defp lock_challenge(%MfaChallenge{id: id}) do
    case Core.Repo.one(from(c in MfaChallenge, where: c.id == ^id, lock: "FOR UPDATE")) do
      %MfaChallenge{} = challenge -> {:ok, challenge}
      _ -> {:error, "invalid mfa challenge"}
    end
  end

  defp verify(%User{} = user, challenge, proof) do
    case {list_devices(user), proof} do
      {[], _} -> {:ok, user}
      {devices, %{code: code}} when is_binary(code) -> verify_any_totp(devices, code, user)
      {devices, %{credential_id: _} = proof} -> verify_webauthn(devices, proof, challenge, user)
      _ -> {:error, "an mfa code or security key response is required"}
    end
  end

  defp verify_any_totp(devices, code, user) do
    devices
    |> Enum.filter(& &1.type == :totp)
    |> Enum.find_value(fn device ->
      case verify_totp(device, code) do
        {:ok, _} -> true
        _ -> nil
      end
    end)
    |> case do
      true -> {:ok, user}
      _ -> {:error, "invalid mfa code"}
    end
  end

  defp verify_totp(%MfaDevice{secret: secret, last_used_at: last, id: id} = device, code) when is_binary(secret) do
    now = System.os_time(:second)
    secret = Base.decode32!(secret, padding: false)
    opts = if last, do: [since: last], else: []
    code = String.replace(code || "", ~r/\s/, "")

    # accepts the previous time step too to tolerate clock drift
    valid? = Enum.any?([now, now - @totp_period], &NimbleTOTP.valid?(secret, code, [time: &1] ++ opts))

    with true <- valid?,
         {1, _} <- consume_totp(device, id, last) do
      {:ok, device}
    else
      _ -> {:error, "invalid mfa code"}
    end
  end
  defp verify_totp(_, _), do: {:error, "invalid mfa code"}

  # optimistic lock on last use so a code can't be redeemed twice by racing requests
  defp consume_totp(_, id, nil) do
    from(d in MfaDevice, where: d.id == ^id and is_nil(d.last_used_at))
    |> Core.Repo.update_all(set: [last_used_at: Timex.now()])
  end
  defp consume_totp(_, id, last) do
    from(d in MfaDevice, where: d.id == ^id and d.last_used_at == ^last)
    |> Core.Repo.update_all(set: [last_used_at: Timex.now()])
  end

  defp verify_webauthn(devices, %{credential_id: cred, authenticator_data: auth, signature: sig, client_data_json: data}, challenge, user) do
    with {:ok, cred} <- b64d(cred),
         {:ok, auth} <- b64d(auth),
         {:ok, sig} <- b64d(sig),
         {:ok, data} <- b64d(data),
         %MfaDevice{type: :webauthn} = device <- Enum.find(devices, & &1.credential_id == cred),
         {:ok, %{sign_count: count}} <- Wax.authenticate(cred, auth, sig, data, MfaChallenge.get_state(challenge)),
         :ok <- check_sign_count(device, count),
         {:ok, _} <- device |> MfaDevice.changeset(%{sign_count: count, last_used_at: Timex.now()}) |> Core.Repo.update() do
      {:ok, user}
    else
      _ -> {:error, "security key verification failed"}
    end
  end
  defp verify_webauthn(_, _, _, _), do: {:error, "security key verification failed"}

  # authenticators that don't keep a counter always report 0, otherwise it must strictly increase or the key was cloned
  defp check_sign_count(%MfaDevice{sign_count: prev}, count) when count == 0 and prev == 0, do: :ok
  defp check_sign_count(%MfaDevice{sign_count: prev}, count) when count > prev, do: :ok
  defp check_sign_count(_, _), do: {:error, :cloned}

  # ------------------------------------------------------------------------------------------------------------
  # challenges
  # ------------------------------------------------------------------------------------------------------------

  defp create_challenge(%User{id: id}, type, state) do
    %MfaChallenge{user_id: id, type: type}
    |> MfaChallenge.put_state(state)
    |> Core.Repo.insert()
  end

  defp fetch_challenge(id, type, %User{id: user_id}) do
    case Core.Repo.get_by(MfaChallenge.unexpired() |> MfaChallenge.for_type(type), id: id, user_id: user_id) do
      %MfaChallenge{} = challenge -> {:ok, challenge}
      _ -> {:error, "invalid or expired challenge"}
    end
  end

  # counts the attempt before anything is verified, so failures can't be retried indefinitely
  defp take_attempt(id) do
    with {:ok, id} <- Ecto.UUID.cast(id),
         {1, [%MfaChallenge{} = challenge]} <- bump_attempts(id) do
      case challenge.attempts > MfaChallenge.max_attempts() do
        true ->
          Core.Repo.delete(challenge, allow_stale: true)
          {:error, "too many failed attempts, please log in again"}
        false -> {:ok, challenge}
      end
    else
      _ -> {:error, "invalid mfa challenge"}
    end
  end

  defp bump_attempts(id) do
    query = MfaChallenge.unexpired() |> MfaChallenge.for_type(:login)

    from(c in query, where: c.id == ^id, select: c)
    |> Core.Repo.update_all(inc: [attempts: 1])
  end

  # ------------------------------------------------------------------------------------------------------------
  # webauthn / totp helpers
  # ------------------------------------------------------------------------------------------------------------

  defp webauthn_assertion([]), do: {nil, nil}
  defp webauthn_assertion(devices) do
    allow = Enum.map(devices, fn %{credential_id: id, public_key: key} ->
      {id, :erlang.binary_to_term(key, [:safe])}
    end)
    challenge = Wax.new_authentication_challenge([allow_credentials: allow] ++ wax_opts())

    {challenge, Jason.encode!(%{
      challenge: b64(challenge.bytes),
      rpId: challenge.rp_id,
      timeout: challenge.timeout * 1000,
      userVerification: challenge.user_verification,
      allowCredentials: Enum.map(devices, &credential_descriptor/1)
    })}
  end

  defp credential_descriptor(%MfaDevice{type: :webauthn, credential_id: id}), do: %{type: "public-key", id: b64(id)}
  defp credential_descriptor(_), do: nil

  defp wax_opts() do
    conf = Core.conf(:webauthn) || []
    host = Core.conf(:hostname)
    [
      origin: Keyword.get(conf, :origin, "https://#{host}"),
      rp_id: Keyword.get(conf, :rp_id, host),
      attestation: "none"
    ]
  end

  defp totp_uri(%User{email: email}, secret),
    do: NimbleTOTP.otpauth_uri("#{@issuer}:#{email}", secret, issuer: @issuer)

  defp b64(bin), do: Base.url_encode64(bin, padding: false)
  defp b64d(bin) when is_binary(bin), do: Base.url_decode64(bin, padding: false)
  defp b64d(_), do: :error
end
