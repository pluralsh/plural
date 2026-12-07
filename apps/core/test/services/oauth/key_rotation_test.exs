defmodule Core.Services.OAuth.KeyRotationTest do
  use ExUnit.Case, async: false
  use Mimic
  alias Core.Clients.Hydra
  alias Core.Clients.Hydra.{JsonWebKey, JsonWebKeySet}
  alias Core.Services.OAuth.KeyRotation

  @set "hydra.openid.id-token"

  defp key_set(kids), do: {:ok, %JsonWebKeySet{keys: Enum.map(kids, &%JsonWebKey{kid: &1, alg: "RS256", use: "sig"})}}

  describe "#rotate/1" do
    test "it adds a new signing key and returns the old ones" do
      expect(Hydra, :get_keys, 2, fn @set ->
        case Process.get(:created) do
          true -> key_set(["old", "new"])
          _ -> key_set(["old"])
        end
      end)
      expect(Hydra, :create_key, fn @set, %{alg: "RS256", use: "sig", kid: "new"} ->
        Process.put(:created, true)
        key_set(["new"])
      end)

      {:ok, %{new: "new", old: ["old"], replaced: []}} = KeyRotation.rotate(kid: "new")
    end

    test "it reports keys hydra dropped when adding the new one" do
      expect(Hydra, :get_keys, 2, fn @set ->
        case Process.get(:created) do
          true -> key_set(["new"])
          _ -> key_set(["old"])
        end
      end)
      expect(Hydra, :create_key, fn @set, _ ->
        Process.put(:created, true)
        key_set(["new"])
      end)

      {:ok, %{new: "new", old: ["old"], replaced: ["old"]}} = KeyRotation.rotate(kid: "new")
    end

    test "it generates a key id if none is given" do
      expect(Hydra, :get_keys, 2, fn @set ->
        case Process.get(:kid) do
          kid when is_binary(kid) -> key_set(["old", kid])
          _ -> key_set(["old"])
        end
      end)
      expect(Hydra, :create_key, fn @set, %{kid: kid} ->
        Process.put(:kid, kid)
        key_set([kid])
      end)

      {:ok, %{new: "id-token-" <> _}} = KeyRotation.rotate()
    end

    test "it won't reuse an existing key id" do
      expect(Hydra, :get_keys, fn @set -> key_set(["old"]) end)
      reject(&Hydra.create_key/2)

      {:error, _} = KeyRotation.rotate(kid: "old")
    end

    test "it fails if hydra doesn't add the key" do
      expect(Hydra, :get_keys, 2, fn @set -> key_set(["old"]) end)
      expect(Hydra, :create_key, fn @set, _ -> key_set(["new"]) end)

      {:error, _} = KeyRotation.rotate(kid: "new")
    end
  end

  describe "#retire/2" do
    test "it deletes the given keys that are in the set" do
      expect(Hydra, :get_keys, fn @set -> key_set(["old", "older", "new"]) end)
      expect(Hydra, :delete_key, 2, fn @set, kid when kid in ["old", "older"] -> :ok end)

      {:ok, ["old", "older"]} = KeyRotation.retire(["old", "older", "missing"])
    end

    test "it refuses to delete every key in the set" do
      expect(Hydra, :get_keys, fn @set -> key_set(["old"]) end)
      reject(&Hydra.delete_key/2)

      {:error, _} = KeyRotation.retire(["old"])
    end

    test "it stops at the first failed delete" do
      expect(Hydra, :get_keys, fn @set -> key_set(["old", "older", "new"]) end)
      expect(Hydra, :delete_key, fn @set, "old" -> {:error, "hydra error"} end)

      {:error, "hydra error"} = KeyRotation.retire(["old", "older"])
    end
  end

  describe "#published/0" do
    test "it lists the key ids hydra publishes" do
      expect(Hydra, :get_public_keys, fn -> key_set(["old", "new"]) end)

      {:ok, ["old", "new"]} = KeyRotation.published()
    end
  end
end
