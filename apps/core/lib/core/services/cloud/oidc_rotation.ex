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
  2. in one transaction (with the instance row locked), point the instance's `OIDCProvider` at the new client
     (bindings and redirect uris are kept), save the new credentials in the instance's configuration, and keep the old
     client mapped to a *retired* copy of the provider (owned by the instance's service account, same bindings, no installation).  Login and consent
     look providers up by client id, so running consoles still on the old credentials can keep logging users in.  If
     this fails the new client is deleted again.  It commits before anything is published, so the credentials the
     deployment might receive always exist in hydra
  3. sync the instance's deployment (shared: service configuration, dedicated: stack environment).  A raise or exit
     is turned into an error

  The sync only hands the new credentials to the deployment, which picks them up asynchronously (and dedicated stacks
  require approval first), so the old client is **never** deleted by default.  `rotate/2` returns its id as `stale`,
  `run/1` lists them in its summary, and `pending/0` lists every retired client still around.  Once the console
  has rolled onto the new credentials, delete the old clients and their retired providers with `clear/1` (it only
  touches providers this module retired for that instance).  Pass
  `clear: true` to do that right after a successful sync instead.

  The retired provider keeps the bindings it had at rotation time; later changes to the instance's bindings don't
  reach it, which only matters until it's cleared.

  The whole sequence runs under the per-instance advisory lock shared with `TokenRotation` (both publish the whole
  saved configuration), so overlapping rotations can't publish stale values; the second one fails immediately.

  If the sync fails, or its outcome is unknown, nothing is deleted and the new credentials stay saved, so the
  deployment works whichever ones it ends up with.  Retry the sync (`Core.Services.Cloud.Workflow.sync/1`) or rotate
  again.  The old client id is logged and stays in `pending/0`.
  """
  import Ecto.Query, only: [from: 2]
  alias Core.Repo
  alias Core.Clients.Hydra
  alias Core.Schema.{ConsoleInstance, Installation, OIDCProvider}
  alias Core.Services.Repositories
  alias Core.Services.Cloud.RotationLock
  alias Core.Services.Cloud.Workflow.{Shared, Dedicated}
  require Logger

  # marks the provider copies kept for rotated-away clients, so cleanup never touches any other provider
  @retired_name "retired-console-login"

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
      Enum.each(stale, fn {name, id} -> Logger.info "old oidc client #{id} of #{name} is still in hydra, delete it with OidcRotation.clear/1 once the console has rolled" end)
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
        do_rotate(inst, Keyword.get(opts, :clear, false))
    end
  end

  @doc """
  Deletes the instance's rotated-away login clients from hydra along with their retired providers, once the console
  is on the new credentials (eg after a dedicated stack run has been approved and applied).  Only providers this
  module retired for this instance's service account are touched, never the one in the instance's configuration or
  any other provider.  Returns the deleted client ids; stops at the first hydra failure, leaving that provider in
  place so it can be retried.
  """
  @spec clear(ConsoleInstance.t) :: {:ok, [binary]} | {:error, term}
  def clear(%ConsoleInstance{id: id}) do
    with {:ok, %ConsoleInstance{owner_id: owner, configuration: conf}} <- fetch(id) do
      from(p in OIDCProvider,
        where: p.owner_id == ^owner and is_nil(p.installation_id) and p.name == ^@retired_name and p.client_id != ^conf.client_id
      )
      |> Repo.all()
      |> Enum.reduce_while({:ok, []}, fn %OIDCProvider{client_id: cid} = retired, {:ok, acc} ->
        with :ok <- delete_client(cid),
             {:ok, _} <- Repo.delete(retired) do
          {:cont, {:ok, [cid | acc]}}
        else
          err -> {:halt, err}
        end
      end)
    end
  end

  @doc """
  Old clients that were rotated away from but not cleared yet, as `{instance name, client_id}`.
  """
  @spec pending() :: [{binary, binary}]
  def pending() do
    from(p in OIDCProvider,
      join: i in ConsoleInstance, on: i.owner_id == p.owner_id,
      where: is_nil(p.installation_id) and p.name == ^@retired_name,
      order_by: [asc: i.name],
      select: {i.name, p.client_id}
    )
    |> Repo.all()
  end

  defp do_rotate(%ConsoleInstance{id: id}, clear?) do
    with_lock(id, fn ->
      with {:ok, old, redirects, method} <- current(id),
           {:ok, %{client_id: cid, client_secret: secret}} <- create_client(redirects, method),
           {:ok, inst} <- swap(id, cid, secret),
           {:ok, _} <- sync_or_log(inst, old),
           :ok <- maybe_clear(inst, clear?) do
        {:ok, %{instance: inst, stale: if(clear?, do: nil, else: old)}}
      end
    end)
  rescue
    e -> {:error, Exception.message(e)}
  catch
    :exit, reason -> {:error, {:exit, reason}}
  end

  defp sync_or_log(%ConsoleInstance{name: name} = inst, old) do
    case sync(inst) do
      {:ok, _} = res -> res
      err ->
        Logger.warning "oidc sync of #{name} failed, old client #{old} is retained (see OidcRotation.pending/0)"
        err
    end
  end

  # the client id the instance currently uses, plus what's needed to recreate it
  defp current(id) do
    with {:ok, %ConsoleInstance{owner_id: owner}} <- fetch(id),
         %Installation{oidc_provider: %OIDCProvider{} = provider} <- installation(owner) do
      {:ok, provider.client_id, %{redirect_uris: provider.redirect_uris}, provider.auth_method || :post}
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

  defp create_client(attrs, method) do
    case Repositories.create_oidc_client(attrs, method) do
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
           provider <- Repo.preload(provider, [:bindings]),
           {:ok, _} <- provider |> OIDCProvider.changeset(%{client_id: cid, client_secret: secret}) |> Repo.update(),
           {:ok, _} <- retire(provider, owner),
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

  # keeps the provider's previous client resolvable (by client id) until it's cleared
  defp retire(%OIDCProvider{} = provider, owner_id) do
    %OIDCProvider{}
    |> OIDCProvider.changeset(%{
      name: @retired_name,
      description: "previous login client of a rotated console oidc provider",
      client_id: provider.client_id,
      client_secret: provider.client_secret,
      redirect_uris: provider.redirect_uris,
      auth_method: provider.auth_method,
      owner_id: owner_id,
      bindings: Enum.map(provider.bindings, &%{user_id: &1.user_id, group_id: &1.group_id})
    })
    |> Repo.insert()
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

  defp maybe_clear(%ConsoleInstance{} = inst, true) do
    with {:ok, _} <- clear(inst), do: :ok
  end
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

  defp with_lock(id, fun), do: RotationLock.with_lock(id, fun)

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
