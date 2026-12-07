defmodule Core.Clients.HydraTest do
  use ExUnit.Case, async: false
  use Mimic
  alias Core.Clients.Hydra
  alias Core.Clients.Hydra.{JsonWebKey, JsonWebKeySet}

  @jwks %{keys: [%{kid: "a", alg: "RS256", use: "sig", kty: "RSA", n: "modulus", d: "private exponent"}]}

  describe "#get_keys/1" do
    test "it lists a key set from the admin api without key material" do
      expect(HTTPoison, :get, fn url, _ ->
        assert String.ends_with?(url, "/keys/hydra.openid.id-token")
        {:ok, %HTTPoison.Response{status_code: 200, body: Jason.encode!(@jwks)}}
      end)

      {:ok, %JsonWebKeySet{keys: [key]}} = Hydra.get_keys("hydra.openid.id-token")

      assert key == %JsonWebKey{kid: "a", alg: "RS256", use: "sig", kty: "RSA"}
    end
  end

  describe "#create_key/2" do
    test "it posts the key attributes to the set" do
      expect(HTTPoison, :post, fn url, body, _ ->
        assert String.ends_with?(url, "/keys/hydra.openid.id-token")
        assert Jason.decode!(body) == %{"alg" => "RS256", "use" => "sig", "kid" => "a"}
        {:ok, %HTTPoison.Response{status_code: 201, body: Jason.encode!(@jwks)}}
      end)

      {:ok, %JsonWebKeySet{keys: [%JsonWebKey{kid: "a"}]}} =
        Hydra.create_key("hydra.openid.id-token", %{alg: "RS256", use: "sig", kid: "a"})
    end
  end

  describe "#delete_key/2" do
    test "it deletes a single key" do
      expect(HTTPoison, :delete, fn url, _ ->
        assert String.ends_with?(url, "/keys/hydra.openid.id-token/a")
        {:ok, %HTTPoison.Response{status_code: 204, body: ""}}
      end)

      :ok = Hydra.delete_key("hydra.openid.id-token", "a")
    end

    test "it returns an error if hydra doesn't delete the key" do
      expect(HTTPoison, :delete, fn _, _ -> {:ok, %HTTPoison.Response{status_code: 404, body: "not found"}} end)

      {:error, _} = Hydra.delete_key("hydra.openid.id-token", "a")
    end
  end
end
