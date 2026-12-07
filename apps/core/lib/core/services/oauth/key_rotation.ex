defmodule Core.Services.OAuth.KeyRotation do
  @moduledoc """
  Rotates the key hydra signs id tokens with (the `hydra.openid.id-token` json web key set).  Hydra keeps its keys in
  its own database rather than its config, so there's no helm value for this.  Meant to be run manually from a remote
  console, eg:

      {:ok, %{new: new, old: old}} = Core.Services.OAuth.KeyRotation.rotate()
      Core.Services.OAuth.KeyRotation.published()    # should list `new` alongside `old`
      Core.Services.OAuth.KeyRotation.retire(old)    # once tokens signed with `old` have expired

  `rotate/1` adds a new key to the set.  Hydra signs with the newest key in a set, and keeps publishing every key in
  it at `/.well-known/jwks.json`, so tokens signed with the old keys still verify until `retire/2` deletes them.
  Id tokens last an hour by default, so wait that long unless the old keys are believed compromised.

  If hydra's system secret is being rotated too, do that first and let hydra restart with the new secret first in
  the list, so the new key is stored encrypted with it.
  """
  require Logger
  alias Core.Clients.Hydra
  alias Core.Clients.Hydra.{JsonWebKey, JsonWebKeySet}

  @set "hydra.openid.id-token"

  @type error :: {:error, term}

  @doc """
  The key ids in a key set, from the admin api
  """
  @spec kids(binary) :: {:ok, [binary]} | error
  def kids(set \\ @set) do
    with {:ok, %JsonWebKeySet{keys: keys}} <- Hydra.get_keys(set),
      do: {:ok, key_ids(keys)}
  end

  @doc """
  The key ids hydra publishes at `/.well-known/jwks.json`, ie what clients verify id tokens against
  """
  @spec published() :: {:ok, [binary]} | error
  def published() do
    with {:ok, %JsonWebKeySet{keys: keys}} <- Hydra.get_public_keys(),
      do: {:ok, key_ids(keys)}
  end

  @doc """
  Adds a new signing key to the set.  Returns the new key id, and the ids that were there before, which are the ones
  to pass to `retire/2` later.  `replaced` lists any of those hydra dropped when the key was added, since tokens they
  signed stop verifying straight away.

  Options:
  * `:set` - the key set, defaults to `hydra.openid.id-token`
  * `:alg` - the key algorithm, defaults to `RS256`
  * `:kid` - the new key id, defaults to one based on the current time
  """
  @spec rotate(keyword) :: {:ok, %{new: binary, old: [binary], replaced: [binary]}} | error
  def rotate(opts \\ []) do
    set = Keyword.get(opts, :set, @set)
    kid = Keyword.get_lazy(opts, :kid, &new_kid/0)

    with {:ok, old} <- kids(set),
         :ok <- unused(kid, old),
         {:ok, _} <- Hydra.create_key(set, %{alg: Keyword.get(opts, :alg, "RS256"), use: "sig", kid: kid}),
         {:ok, current} <- kids(set),
         :ok <- created(kid, current) do
      replaced = old -- current
      if replaced != [], do: Logger.warning("creating #{kid} in #{set} dropped keys #{inspect(replaced)}")
      {:ok, %{new: kid, old: old, replaced: replaced}}
    end
  end

  @doc """
  Deletes the given keys from the set.  Refuses to delete every key in it, since hydra would have nothing left to sign
  with.  Ids that aren't in the set are skipped.
  """
  @spec retire([binary], binary) :: {:ok, [binary]} | error
  def retire(kids, set \\ @set) when is_list(kids) do
    with {:ok, current} <- kids(set),
         :ok <- keeps_one(current, kids, set) do
      Enum.filter(current, & &1 in kids)
      |> Enum.reduce_while({:ok, []}, fn kid, {:ok, deleted} ->
        case Hydra.delete_key(set, kid) do
          :ok -> {:cont, {:ok, [kid | deleted]}}
          err -> {:halt, err}
        end
      end)
      |> case do
        {:ok, deleted} -> {:ok, Enum.reverse(deleted)}
        err -> err
      end
    end
  end

  defp keeps_one(current, kids, set) do
    case current -- kids do
      [] -> {:error, "refusing to delete every key in #{set}"}
      _ -> :ok
    end
  end

  defp unused(kid, kids) do
    case kid in kids do
      true -> {:error, "key #{kid} already exists"}
      false -> :ok
    end
  end

  defp created(kid, kids) do
    case kid in kids do
      true -> :ok
      false -> {:error, "hydra didn't add key #{kid}"}
    end
  end

  defp key_ids(keys) do
    Enum.map(keys, fn %JsonWebKey{kid: kid} -> kid end)
    |> Enum.uniq()
  end

  defp new_kid(), do: "id-token-#{DateTime.to_unix(DateTime.utc_now())}"
end
