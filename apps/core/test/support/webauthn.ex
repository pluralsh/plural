defmodule Core.Test.Webauthn do
  @moduledoc "A software es256 authenticator, enough to drive `Core.Services.Mfa` through real webauthn ceremonies in tests"
  defstruct [:cred_id, :pub, :priv, sign_count: 0]

  def new() do
    {pub, priv} = :crypto.generate_key(:ecdh, :secp256r1)
    %__MODULE__{cred_id: :crypto.strong_rand_bytes(32), pub: pub, priv: priv}
  end

  def origin(), do: "https://#{Core.conf(:hostname)}"
  def rp_id_hash(), do: :crypto.hash(:sha256, Core.conf(:hostname))

  @doc "answers the json creation options from `Mfa.begin_webauthn/1`, returning the registration attributes"
  def register(%__MODULE__{} = key, %{id: id, options: options}) do
    %{"challenge" => challenge} = Jason.decode!(options)
    client_data = Jason.encode!(%{type: "webauthn.create", challenge: challenge, origin: origin()})

    <<4, x::binary-size(32), y::binary-size(32)>> = key.pub
    cose = CBOR.encode(%{1 => 2, 3 => -7, -1 => 1, -2 => bytes(x), -3 => bytes(y)})
    auth_data =
      rp_id_hash() <> <<0x41>> <> <<key.sign_count::32>> <> <<0::128>> <>
      <<byte_size(key.cred_id)::16>> <> key.cred_id <> cose

    att = CBOR.encode(%{"fmt" => "none", "attStmt" => %{}, "authData" => bytes(auth_data)})
    %{challenge_id: id, attestation_object: b64(att), client_data_json: b64(client_data)}
  end

  @doc "answers the json request options from a login challenge, returning the proof and the advanced key"
  def assert(%__MODULE__{} = key, options) do
    %{"challenge" => challenge} = Jason.decode!(options)
    count = key.sign_count + 1
    client_data = Jason.encode!(%{type: "webauthn.get", challenge: challenge, origin: origin()})
    auth_data = rp_id_hash() <> <<0x01>> <> <<count::32>>
    sig = :crypto.sign(:ecdsa, :sha256, auth_data <> :crypto.hash(:sha256, client_data), [key.priv, :secp256r1])

    {%{
      credential_id: b64(key.cred_id),
      authenticator_data: b64(auth_data),
      signature: b64(sig),
      client_data_json: b64(client_data)
    }, %{key | sign_count: count}}
  end

  defp bytes(bin), do: %CBOR.Tag{tag: :bytes, value: bin}
  defp b64(bin), do: Base.url_encode64(bin, padding: false)
end
