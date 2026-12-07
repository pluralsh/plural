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

  Unlike `Core.Services.Cloud.JwtRotation`, each instance is rotated in a single database transaction:

  1. mint a new persisted token for the service account
  2. save it as the instance's `plural_token`
  3. sync the instance's deployment with it (shared: service configuration, dedicated: stack environment)
  4. delete the service account's other persisted tokens (the previous embedded one, plus any left behind)

  If any step fails (including a sync that raises or exits) everything rolls back: the instance keeps its old token
  and nothing is deleted, so a failed instance can simply be rotated again.

  The sync only hands the new token to the deployment, which picks it up asynchronously.  Wiping the old token in
  the same transaction means a running console can't call plural until it rolls onto the new one.  Dedicated stacks
  require approval, so by default they are **not** wiped; approve the run and then call `wipe/1` for the instance.
  Pass `wipe: true` or `wipe: false` to override the default either way.
  """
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
  Deletes every persisted token of the instance's service account except the one currently embedded in its
  configuration.  Use it for dedicated instances once the stack run applying a rotation has been approved.
  """
  @spec wipe(ConsoleInstance.t) :: {:ok, non_neg_integer} | {:error, term}
  def wipe(%ConsoleInstance{owner_id: owner, configuration: %{plural_token: token}}) when is_binary(token) and is_binary(owner) do
    case Repo.get_by(PersistedToken, token: token, user_id: owner) do
      %PersistedToken{id: keep} -> {:ok, delete_others(owner, keep)}
      _ -> {:error, "the embedded plural token isn't a token of the instance's service account, refusing to wipe"}
    end
  end
  def wipe(_), do: {:error, "instance has no plural token"}

  defp do_rotate(%ConsoleInstance{owner_id: owner} = inst, wipe?) do
    Repo.transaction(fn ->
      with {:ok, owner} <- fetch_owner(owner),
           {:ok, %PersistedToken{id: keep, token: token}} <- Users.create_persisted_token(owner),
           {:ok, inst} <- persist(inst, token),
           {:ok, _} <- sync(inst) do
        if wipe?, do: delete_others(owner.id, keep)
        inst
      else
        {:error, err} -> Repo.rollback(err)
        err -> Repo.rollback(err)
      end
    end)
  rescue
    e -> {:error, Exception.message(e)}
  catch
    :exit, reason -> {:error, {:exit, reason}}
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
