defmodule Core.Services.Cloud.OidcRotation do
  @moduledoc """
  Rotates the oidc provider of every cloud console instance, ie the hydra client the console uses to let users log in
  with plural (`configuration.client_id` / `configuration.client_secret`).  Meant to be run manually from a remote
  console on a **worker** pod (dedicated syncs need `Core.Services.Cloud.Poller`), eg:

      Core.Services.Cloud.OidcRotation.run()                    # every instance
      Core.Services.Cloud.OidcRotation.run(type: :shared)
      Core.Services.Cloud.OidcRotation.run(type: :dedicated)    # single tenant instances
      Core.Services.Cloud.OidcRotation.run(dry_run: true)       # log what would be rotated, change nothing
      Core.Services.Cloud.OidcRotation.rotate(Core.Services.Cloud.get_instance_by_name("name"))

  For each instance:

  1. register a new client in hydra with the old provider's redirect uris and auth method
  2. in one transaction (with the instance row locked), point the instance's `OIDCProvider` at the new client (bindings
     and redirect uris are kept) and save the new credentials in the instance's configuration.  If this fails the new
     client is deleted again.  It commits before anything is published, so the credentials the deployment might
     receive always exist in hydra
  3. sync the instance's deployment (shared: service configuration, dedicated: stack environment).  A raise or exit
     is turned into an error
  4. only if the sync succeeded, delete the old client from hydra (see `clear/1`)

  The whole sequence runs under a per-instance advisory lock, so overlapping rotations can't publish credentials out
  of order; the second one fails immediately with an error.

  If the sync fails, or its outcome is unknown, the old client is *not* deleted, so the deployment works whichever
  credentials it ends up with.  The saved credentials are the new ones, so retrying the sync
  (`Core.Services.Cloud.Workflow.sync/1`) works.  The old client's id is then only recoverable from the error log, so
  prefer fixing the sync and rotating again, which leaves one stale client behind per failed attempt.

  Dedicated stacks require approval before the console picks up the new credentials, so by default their old client
  is **not** cleared.  `rotate/2` returns the id of the client left behind as `stale`, and `run/1` lists them in its
  summary; once the stack run is approved, delete it with `clear/1`.  Pass `clear: true` or `clear: false` to
  override the default either way.
  """
  import Ecto.Query, only: [from: 2]
  alias Core.Repo
  alias Core.Clients.Hydra
  alias Core.Schema.{ConsoleInstance, Installation, OIDCProvider}
  alias Core.Services.Repositories
  alias Core.Services.Cloud.Workflow.{Shared, Dedicated}
  require Logger

  @type rotated :: %{instance: ConsoleInstance.t, stale: binary | nil}
  @type result :: {:ok, rotated} | {:error, term}

  @doc """
  Rotates the oidc provider of all instances (optionally only of one tenancy type) and returns a summary.  `stale`
  holds `{name, client_id}` for old clients that were left in hydra and still need `clear/1`.
  """
  @spec run(keyword) :: %{ok: [binary], error: [{binary, term}], stale: [{binary, binary}]}
  def run(opts \\ []) do
    opts
    |> query()
    |> ConsoleInstance.stream()
    |> Repo.stream(method: :keyset)
    |> Core.throttle(count: 10, pause: :timer.seconds(1))
    |> Enum.reduce(%{ok: [], error: [], stale: []}, fn inst, acc ->
      case rotate(inst, opts) do
        {:ok, %{stale: nil}} -> %{acc | ok: [inst.name | acc.ok]}
        {:ok, %{stale: id}} -> %{acc | ok: [inst.name | acc.ok], stale: [{inst.name, id} | acc.stale]}
        {:error, err} -> %{acc | error: [{inst.name, err} | acc.error]}
      end
    end)
    |> tap(fn %{ok: ok, error: errs, stale: stale} ->
      Logger.info "rotated oidc providers for #{length(ok)} instances, #{length(errs)} failures"
      Enum.each(errs, fn {name, err} -> Logger.error "failed to rotate oidc provider for #{name}: #{inspect(err)}" end)
      Enum.each(stale, fn {name, id} -> Logger.info "old oidc client #{id} of #{name} is still in hydra, delete it with OidcRotation.clear/1" end)
    end)
  end

  @doc """
  Rotates the oidc provider of a single instance.
  """
  @spec rotate(ConsoleInstance.t, keyword) :: result
  def rotate(inst, opts \\ [])

  def rotate(%ConsoleInstance{external_id: id, name: name} = inst, _) when not is_binary(id) do
    Logger.info "skipping #{name}, it has not been deployed yet"
    {:ok, %{instance: inst, stale: nil}}
  end

  def rotate(%ConsoleInstance{owner_id: nil, name: name}, _),
    do: {:error, "instance #{name} has no service account"}

  def rotate(%ConsoleInstance{name: name, type: type} = inst, opts) do
    case Keyword.get(opts, :dry_run, false) do
      true ->
        Logger.info "[dry run] would rotate oidc provider for #{type} instance #{name}"
        {:ok, %{instance: inst, stale: nil}}
      _ ->
        Logger.info "rotating oidc provider for #{type} instance #{name}"
        do_rotate(inst, Keyword.get(opts, :clear, type != :dedicated))
    end
  end

  @doc """
  Deletes an old client from hydra, eg one returned as `stale` by a dedicated rotation once its stack run has been
  approved.  Refuses to delete a client that is still in use by any provider.
  """
  @spec clear(binary) :: :ok | {:error, term}
  def clear(client_id) when is_binary(client_id) do
    case Repo.get_by(OIDCProvider, client_id: client_id) do
      nil -> delete_client(client_id)
      _ -> {:error, "client #{client_id} is still in use, refusing to delete it"}
    end
  end

  defp do_rotate(%ConsoleInstance{id: id}, clear?) do
    with_lock(id, fn ->
      with {:ok, old, redirects, method} <- current(id),
           {:ok, %{client_id: cid, client_secret: secret}} <- create_client(redirects, method),
           {:ok, inst} <- swap(id, cid, secret),
           {:ok, _} <- sync(inst),
           :ok <- maybe_clear(old, clear?) do
        {:ok, %{instance: inst, stale: if(clear?, do: nil, else: old)}}
      end
    end)
  rescue
    e -> {:error, Exception.message(e)}
  catch
    :exit, reason -> {:error, {:exit, reason}}
  end

  # the client id the instance currently uses, plus what's needed to recreate it
  defp current(id) do
    with {:ok, %ConsoleInstance{owner_id: owner}} <- fetch(id),
         %Installation{oidc_provider: %OIDCProvider{} = provider} <- installation(owner) do
      {:ok, provider.client_id, provider.redirect_uris || [], provider.auth_method || :post}
    else
      {:error, _} = err -> err
      _ -> {:error, "instance #{id} has no oidc provider"}
    end
  end

  defp installation(owner_id) do
    repo = Repositories.get_repository_by_name!("console")

    Repositories.get_installation(owner_id, repo.id)
    |> Repo.preload([:oidc_provider])
  end

  defp create_client(redirects, method) do
    case Repositories.create_oidc_client(redirects, method) do
      {:ok, %{client_id: cid, client_secret: secret}} = res when is_binary(cid) and is_binary(secret) -> res
      {:ok, _} -> {:error, "hydra returned a client without credentials"}
      err -> err
    end
  end

  # points the provider and the instance configuration at the new client atomically, on the freshly loaded and
  # locked instance.  The new client is removed again if that fails.
  defp swap(id, cid, secret) do
    Repo.transaction(fn ->
      with {:ok, %ConsoleInstance{owner_id: owner} = inst} <- lock(id),
           %Installation{oidc_provider: %OIDCProvider{} = provider} <- installation(owner),
           {:ok, _} <- provider |> OIDCProvider.changeset(%{client_id: cid, client_secret: secret}) |> Repo.update(),
           {:ok, inst} <- persist(inst, cid, secret) do
        Repo.preload(inst, [:cluster, :postgres])
      else
        {:error, err} -> Repo.rollback(err)
        _ -> Repo.rollback("instance #{id} has no oidc provider")
      end
    end)
    |> case do
      {:error, _} = err ->
        discard(cid)
        err
      res -> res
    end
  end

  defp persist(%ConsoleInstance{} = inst, cid, secret) do
    inst
    |> Ecto.Changeset.change()
    |> Ecto.Changeset.put_embed(:configuration, Ecto.Changeset.change(inst.configuration, %{client_id: cid, client_secret: secret}))
    |> Repo.update()
  end

  defp fetch(id) do
    case Repo.get(ConsoleInstance, id) do
      %ConsoleInstance{} = inst -> {:ok, inst}
      _ -> {:error, "instance #{id} not found"}
    end
  end

  defp lock(id) do
    case Repo.one(from(i in ConsoleInstance, where: i.id == ^id, lock: "FOR UPDATE")) do
      %ConsoleInstance{} = inst -> {:ok, inst}
      _ -> {:error, "instance #{id} not found"}
    end
  end

  defp maybe_clear(old, true), do: delete_client(old)
  defp maybe_clear(_, _), do: :ok

  defp delete_client(client_id) do
    case Hydra.delete_client(client_id) do
      :ok -> :ok
      err ->
        Logger.error "failed to delete old oidc client #{client_id}: #{inspect(err)}"
        {:error, {:clear_failed, client_id}}
    end
  end

  defp discard(client_id) do
    case Hydra.delete_client(client_id) do
      :ok -> :ok
      err -> Logger.error "failed to clean up unused oidc client #{client_id}: #{inspect(err)}"
    end
  end

  # Serializes everything that publishes or deletes an instance's oidc credentials, sync included.  A session level
  # advisory lock is held on one checked out connection, while the swap transaction on it still commits on its own.
  # It's taken without waiting, so an overlapping rotation fails fast instead of queueing.
  defp with_lock(id, fun) do
    key = "oidc_rotation:" <> id

    Repo.checkout(fn ->
      case Repo.query!("SELECT pg_try_advisory_lock(hashtextextended($1, 0))", [key]) do
        %{rows: [[true]]} ->
          try do
            fun.()
          after
            Repo.query!("SELECT pg_advisory_unlock(hashtextextended($1, 0))", [key])
          end
        _ -> {:error, "another oidc rotation of instance #{id} is already running"}
      end
    end)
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
