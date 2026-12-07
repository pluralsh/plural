defmodule Core.Services.Cloud.TokenRotation do
  @moduledoc """
  Rotates the plural token embedded in every cloud console instance's configuration (`configuration.plural_token`).
  That token is a persisted token of the instance's cloud service account (`owner`).  Meant to be run manually from a
  remote console on a **worker** pod (dedicated syncs need `Core.Services.Cloud.Poller`), eg:

      Core.Services.Cloud.TokenRotation.run()                    # every instance
      Core.Services.Cloud.TokenRotation.run(type: :shared)
      Core.Services.Cloud.TokenRotation.run(type: :dedicated)
      Core.Services.Cloud.TokenRotation.run(dry_run: true)       # log what would be rotated, change nothing
      Core.Services.Cloud.TokenRotation.rotate(Core.Services.Cloud.get_instance_by_name("name"))

  Unlike `Core.Services.Cloud.JwtRotation`, the database changes are atomic, and the old token is only deleted once
  the new one is known to have been handed to the deployment.  For each instance:

  1. in one transaction (with the instance row locked), mint a new persisted token for the service account and save
     it as the instance's `plural_token`.  This commits before anything is published, so the token the deployment
     might receive is always valid
  2. sync the instance's deployment with it (shared: service configuration, dedicated: stack environment).  A raise
     or exit is turned into an error
  3. only if the sync succeeded, delete the service account's other persisted tokens (see `wipe/1`)

  The whole sequence runs under a per-instance advisory lock (also taken by `wipe/1`), so overlapping rotations
  can't publish tokens out of order; the second one fails immediately with an error.

  If the sync fails, or its outcome is unknown (eg a timeout after the console applied it), the old token is *not*
  deleted and the new one stays valid, so the deployment works whichever one it ends up with.  The instance's saved
  `plural_token` is the new one, so retrying the sync (`Core.Services.Cloud.Workflow.sync/1`) or rotating again both
  work; the next successful rotation wipes whatever was left behind.

  The sync only hands the new token to the deployment, which picks it up asynchronously.  Wiping right after means a
  running console can't call plural until it rolls onto the new token.  Dedicated stacks require approval, so by
  default they are **not** wiped; approve the run and then call `wipe/1` for the instance.  Pass `wipe: true` or
  `wipe: false` to override the default either way.
  """
  import Ecto.Query, only: [from: 2]
  alias Core.Repo
  alias Core.Schema.{ConsoleInstance, PersistedToken}
  alias Core.Services.Users
  alias Core.Services.Cloud.Workflow.{Shared, Dedicated}
  require Logger

  @type result :: {:ok, ConsoleInstance.t} | {:error, term}

  @doc """
  Rotates the plural token of all instances (optionally only of one tenancy type) and returns a summary.
  """
  @spec run(keyword) :: %{ok: [binary], error: [{binary, term}]}
  def run(opts \\ []) do
    opts
    |> query()
    |> ConsoleInstance.stream()
    |> Repo.stream(method: :keyset)
    |> Core.throttle(count: 10, pause: :timer.seconds(1))
    |> Enum.reduce(%{ok: [], error: []}, fn inst, acc ->
      case rotate(inst, opts) do
        {:ok, _} -> %{acc | ok: [inst.name | acc.ok]}
        {:error, err} -> %{acc | error: [{inst.name, err} | acc.error]}
      end
    end)
    |> tap(fn %{ok: ok, error: errs} ->
      Logger.info "rotated plural tokens for #{length(ok)} instances, #{length(errs)} failures"
      Enum.each(errs, fn {name, err} -> Logger.error "failed to rotate plural token for #{name}: #{inspect(err)}" end)
    end)
  end

  @doc """
  Rotates the plural token of a single instance, all or nothing.
  """
  @spec rotate(ConsoleInstance.t, keyword) :: result
  def rotate(inst, opts \\ [])

  def rotate(%ConsoleInstance{external_id: id, name: name} = inst, _) when not is_binary(id) do
    Logger.info "skipping #{name}, it has not been deployed yet"
    {:ok, inst}
  end

  def rotate(%ConsoleInstance{owner_id: nil, name: name}, _),
    do: {:error, "instance #{name} has no service account"}

  def rotate(%ConsoleInstance{name: name, type: type} = inst, opts) do
    case Keyword.get(opts, :dry_run, false) do
      true ->
        Logger.info "[dry run] would rotate plural token for #{type} instance #{name}"
        {:ok, inst}
      _ ->
        Logger.info "rotating plural token for #{type} instance #{name}"
        do_rotate(inst, Keyword.get(opts, :wipe, type != :dedicated))
    end
  end

  @doc """
  Deletes every persisted token of the instance's service account except the one currently saved as its
  `plural_token`.  Use it for dedicated instances once the stack run applying a rotation has been approved.

  The instance is reloaded and locked first, so it's the saved token that's kept, not whatever the given struct
  says, and a concurrent rotation can't swap it mid-wipe.
  """
  @spec wipe(ConsoleInstance.t) :: {:ok, non_neg_integer} | {:error, term}
  def wipe(%ConsoleInstance{id: id}), do: with_lock(id, fn -> do_wipe(id) end)

  defp do_wipe(id) do
    Repo.transaction(fn ->
      with {:ok, %ConsoleInstance{owner_id: owner, configuration: %{plural_token: token}}} when is_binary(token) and is_binary(owner) <- lock(id),
           %PersistedToken{id: keep} <- Repo.get_by(PersistedToken, token: token, user_id: owner) do
        delete_others(owner, keep)
      else
        {:ok, _} -> Repo.rollback("instance has no plural token")
        nil -> Repo.rollback("the saved plural token isn't a token of the instance's service account, refusing to wipe")
        {:error, err} -> Repo.rollback(err)
      end
    end)
  end

  defp do_rotate(%ConsoleInstance{id: id}, wipe?) do
    with_lock(id, fn ->
      with {:ok, inst} <- mint(id),
           {:ok, _} <- sync(inst),
           {:ok, _} <- maybe_wipe(id, wipe?) do
        {:ok, inst}
      end
    end)
  rescue
    e -> {:error, Exception.message(e)}
  catch
    :exit, reason -> {:error, {:exit, reason}}
  end

  # new token + saved configuration, atomically, on the freshly loaded and locked instance
  defp mint(id) do
    Repo.transaction(fn ->
      with {:ok, %ConsoleInstance{owner_id: owner_id} = inst} <- lock(id),
           {:ok, owner} <- fetch_owner(owner_id),
           {:ok, %PersistedToken{token: token}} <- Users.create_persisted_token(owner),
           {:ok, inst} <- persist(inst, token) do
        Repo.preload(inst, [:cluster, :postgres])
      else
        {:error, err} -> Repo.rollback(err)
        err -> Repo.rollback(err)
      end
    end)
  end

  defp lock(id) do
    case Repo.one(from(i in ConsoleInstance, where: i.id == ^id, lock: "FOR UPDATE")) do
      %ConsoleInstance{} = inst -> {:ok, inst}
      _ -> {:error, "instance #{id} not found"}
    end
  end

  defp maybe_wipe(id, true), do: do_wipe(id)
  defp maybe_wipe(_, _), do: {:ok, 0}

  # Serializes everything that publishes or deletes an instance's tokens, sync included, which a row lock can't do
  # without holding a transaction open across the remote call (and so rolling the new token back if it fails).  A
  # session level advisory lock is held on one checked out connection, while the token transaction on it still
  # commits on its own.  It's taken without waiting, so an overlapping rotation fails fast instead of queueing.
  defp with_lock(id, fun) do
    key = "plural_token_rotation:" <> id

    Repo.checkout(fn ->
      case Repo.query!("SELECT pg_try_advisory_lock(hashtextextended($1, 0))", [key]) do
        %{rows: [[true]]} ->
          try do
            fun.()
          after
            Repo.query!("SELECT pg_advisory_unlock(hashtextextended($1, 0))", [key])
          end
        _ -> {:error, "another token rotation of instance #{id} is already running"}
      end
    end)
  end

  defp fetch_owner(id) do
    case Users.get_user(id) do
      %Core.Schema.User{} = user -> {:ok, user}
      _ -> {:error, "service account #{id} not found"}
    end
  end

  defp persist(%ConsoleInstance{} = inst, token) do
    inst
    |> Ecto.Changeset.change()
    |> Ecto.Changeset.put_embed(:configuration, Ecto.Changeset.change(inst.configuration, %{plural_token: token}))
    |> Repo.update()
  end

  defp delete_others(owner_id, keep) do
    {count, _} =
      PersistedToken.for_user(owner_id)
      |> PersistedToken.excluding(keep)
      |> Repo.delete_all()

    count
  end

  defp sync(%ConsoleInstance{type: :dedicated} = inst), do: Dedicated.sync(inst) |> wrap()
  defp sync(%ConsoleInstance{} = inst), do: Shared.sync(inst) |> wrap()

  defp wrap(:ok), do: {:ok, nil}
  defp wrap(res), do: res

  defp query(opts) do
    case Keyword.get(opts, :type) do
      type when type in ~w(shared dedicated)a -> ConsoleInstance.for_type(type)
      nil -> ConsoleInstance
    end
  end
end
