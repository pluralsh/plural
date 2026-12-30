defmodule Console.OIDC.ProviderConfigurationTest do
  use ExUnit.Case, async: true
  use Mimic
  alias Console.OIDC.ProviderConfiguration

  @issuer "https://issuer.example.com"

  describe "#fetch/2" do
    test "it ignores entries cached by a pod running another oidcc version" do
      conf = %Oidcc.ProviderConfiguration{issuer: @issuer, jwks_uri: "#{@issuer}/jwks"}
      jwks = JOSE.JWK.generate_key(16)
      stale = {Map.delete(conf, :issuer_regex), jwks}

      stub(Console.TestCache, :get, fn
        {:oidc_provider_config, @issuer} -> stale
        {:oidc_provider_config, ~c"3.3.0", @issuer} -> stale
        _ -> nil
      end)
      expect(Oidcc.ProviderConfiguration, :load_configuration, fn @issuer, _ -> {:ok, {conf, 1_000}} end)
      expect(Oidcc.ProviderConfiguration, :load_jwks, fn _ -> {:ok, {jwks, 1_000}} end)

      {:ok, {found, ^jwks}} = ProviderConfiguration.fetch(@issuer)

      assert %Oidcc.ClientContext{} = Oidcc.ClientContext.from_manual(found, jwks, "app", "secret", %{})
      assert found == conf
    end

    test "it reuses what it cached" do
      conf = %Oidcc.ProviderConfiguration{issuer: @issuer, jwks_uri: "#{@issuer}/jwks"}
      jwks = JOSE.JWK.generate_key(16)
      me = self()

      stub(Oidcc.ProviderConfiguration, :load_configuration, fn @issuer, _ -> {:ok, {conf, 1_000}} end)
      stub(Oidcc.ProviderConfiguration, :load_jwks, fn _ -> {:ok, {jwks, 1_000}} end)
      expect(Console.TestCache, :put, fn key, val, _ -> send(me, {:cached, key, val}) end)
      {:ok, {^conf, ^jwks}} = ProviderConfiguration.fetch(@issuer)
      assert_receive {:cached, key, val}

      stub(Console.TestCache, :get, fn ^key -> val end)
      reject(&Oidcc.ProviderConfiguration.load_configuration/2)
      {:ok, {^conf, ^jwks}} = ProviderConfiguration.fetch(@issuer)
    end
  end
end
