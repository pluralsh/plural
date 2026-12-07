defmodule Core.Services.Cloud.JwtRotation do
  @moduledoc """
  Rotates the jwt secret of every cloud console instance.  Meant to be run manually from a remote console, eg:

      Core.Services.Cloud.JwtRotation.run()                     # every instance
      Core.Services.Cloud.JwtRotation.run(type: :shared)        # only shared tenancy instances
      Core.Services.Cloud.JwtRotation.run(type: :dedicated)     # only dedicated tenancy instances
      Core.Services.Cloud.JwtRotation.run(dry_run: true)        # log what would be rotated, change nothing
      Core.Services.Cloud.JwtRotation.rotate(Core.Services.Cloud.get_instance_by_name("name"))

  For each instance the new secret is persisted first, since the db is the source of truth, and then synced to the
  instance's deployment:

  * shared instances: updates the configuration of the `console-cloud-{name}` service deployment in the shared console
  * dedicated instances: updates the `dedicated-{name}` stack's environment in the dedicated console.  These stacks
    require approval, so the resulting runs need to be approved before the new secret is applied.

  If a sync fails the new secret is still saved.  Rerunning `Core.Services.Cloud.Workflow.sync/1` on that instance (or
  `Core.Services.Cloud.Backfill.run/0` for shared instances) retries the sync without rotating again.

  Rotating the secret invalidates every existing login session for the instance.
  """
  alias Core.Repo
  alias Core.Schema.ConsoleInstance
  alias Core.Services.Cloud.Workflow.{Shared, Dedicated}
  require Logger

  @type result :: {:ok, ConsoleInstance.t} | {:error, term}

  @doc """
  Rotates the jwt secret of all instances (optionally only of one tenancy type) and returns a summary of the results.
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
      Logger.info "rotated jwt secrets for #{length(ok)} instances, #{length(errs)} failures"
      Enum.each(errs, fn {name, err} -> Logger.error "failed to rotate jwt secret for #{name}: #{inspect(err)}" end)
    end)
  end

  @doc """
  Rotates the jwt secret of a single instance and syncs it according to its tenancy type.
  """
  @spec rotate(ConsoleInstance.t, keyword) :: result
  def rotate(inst, opts \\ [])

  def rotate(%ConsoleInstance{external_id: id, name: name} = inst, _) when not is_binary(id) do
    Logger.info "skipping #{name}, it has not been deployed yet"
    {:ok, inst}
  end

  def rotate(%ConsoleInstance{name: name, type: type} = inst, opts) do
    case Keyword.get(opts, :dry_run, false) do
      true ->
        Logger.info "[dry run] would rotate jwt secret for #{type} instance #{name}"
        {:ok, inst}
      _ ->
        Logger.info "rotating jwt secret for #{type} instance #{name}"
        with {:ok, inst} <- persist(inst),
             {:ok, _} <- sync(inst),
          do: {:ok, inst}
    end
  end

  defp persist(%ConsoleInstance{} = inst) do
    inst
    |> Ecto.Changeset.change()
    |> Ecto.Changeset.put_embed(:configuration, Ecto.Changeset.change(inst.configuration, %{jwt_secret: secret()}))
    |> Repo.update()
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

  # matches the generation in Core.Services.Cloud.add_configuration/5
  defp secret(), do: Core.random_alphanum(32) |> Base.encode64()
end
