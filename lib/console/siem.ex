defmodule Console.Siem do
  @moduledoc """
  Exports audit events to the SIEM sinks configured in `DeploymentSettings`.

  Nothing runs unless a sink is configured: `Console.PubSub.Consumers.Siem` filters on `enabled?/0` when
  events are published, and collectors are only started lazily when an event is actually submitted for a sink.
  """
  use Nebulex.Caching
  require Logger
  alias Console.Buffer.Orchestrator
  alias Console.Buffers.Siem, as: Collector
  alias Console.Siem.Event
  alias Console.Schema.{DeploymentSettings, User}
  alias Console.Schema.DeploymentSettings.Siem

  @local_adapter Console.conf(:local_cache)

  @doc """
  The sinks currently configured and enabled.  Cached node-locally for a minute, since this is read for
  every published event
  """
  @spec sinks() :: [Siem.Sink.t]
  @decorate cacheable(cache: @local_adapter, key: :siem_sinks, opts: [ttl: :timer.minutes(1)])
  def sinks() do
    case Console.Deployments.Settings.fetch_consistent() do
      %DeploymentSettings{siem: %Siem{} = siem} -> Siem.active(siem)
      _ -> []
    end
  end

  @spec enabled?() :: boolean
  def enabled?(), do: sinks() != []

  @doc "Fans an event out to every configured sink's collector"
  @spec submit(Event.t) :: :ok
  def submit(%Event{} = event) do
    Enum.each(sinks(), fn %{name: name} -> submit(name, event, 1) end)
  end

  # Exporting is best effort and must never fail (or stall) whatever is being audited, nor stop delivery to the other
  # sinks.  A collector stops itself once idle, so a submit can land on a process that's just exiting, and only an exit
  # that proves the event wasn't accepted is retried (the next attempt starts a fresh collector).  A timeout may have
  # been accepted already, so retrying it could export the event twice.
  defp submit(name, event, retries) do
    Orchestrator.submit(Collector, name, {name, event})
  catch
    :exit, reason ->
      case retries > 0 and not_accepted?(reason) do
        true -> submit(name, event, retries - 1)
        false ->
          Logger.warning "failed to submit an event to siem sink #{name}: #{inspect(reason)}"
          :ok
      end
  end

  defp not_accepted?({reason, {GenServer, :call, _}}), do: reason in [:noproc, :normal, :shutdown] or match?({:shutdown, _}, reason)
  defp not_accepted?(_), do: false

  @doc "Records a request proxied to a cluster through KAS"
  @spec kas_request(User.t | nil, map) :: :ok
  def kas_request(actor, %{} = attrs) do
    if enabled?() do
      Event.new(
        category: :kas,
        type: :cluster_request,
        action: attrs[:method],
        actor: Event.actor(actor),
        item: %{id: attrs[:cluster_id]},
        details: Map.take(attrs, [:method, :path, :response_code]) |> Console.drop_nils()
      )
      |> submit()
    else
      :ok
    end
  end
  @doc """
  Records a step in a temporary credential's lifecycle: defining one, requesting it, approving, denying, cancelling
  and fetching its jwt.  The jwt itself is never included
  """
  @spec temporary_credential(atom, User.t, struct) :: :ok
  def temporary_credential(action, actor, resource) do
    if enabled?() do
      Event.new(
        category: :api,
        type: :temporary_credential,
        action: action,
        actor: Event.actor(actor),
        item: %{id: resource.id},
        details: temporary_credential_details(resource)
      )
      |> submit()
    else
      :ok
    end
  end

  defp temporary_credential_details(%Console.Schema.TemporaryCredentialRequest{} = req) do
    Map.take(req, ~w(credential_id user_id cluster_id group_name duration status approvals_required expires_at)a)
    |> Console.drop_nils()
  end
  defp temporary_credential_details(%Console.Schema.TemporaryCredential{} = cred) do
    Map.take(cred, ~w(name group_name duration approvals_required allow_admin_self_approval sudo_required)a)
  end
  defp temporary_credential_details(_), do: %{}
end
