defmodule Console.GraphQl.Resolvers.Deployments.Observability do
  use Console.GraphQl.Resolvers.Deployments.Base
  require Logger
  import Console.GraphQl.Resolvers.Observability, only: [prom_args: 1]
  alias Console.Schema.{
    User,
    Alert,
    DeploymentSettings,
    ObservabilityProvider,
    ObservabilityWebhook,
    Cluster,
    Service,
    Project,
    ServiceComponent,
    Workbench,
    Monitor,
    Dashboard
  }
  alias Console.Deployments.{Settings, Observability, Services}
  alias Console.Deployments.Observability.Dashboard, as: DashboardRuntime
  alias Console.Deployments.Observability.Webhook.Grafana
  alias Console.Services.Observability, as: ObsSvc
  alias Console.AI.Tools.Workbench.Observability.Metrics

  @default_offset 30 * 60
  @nano 1_000_000_000

  def get_observability_provider(%{id: id}, _) when is_binary(id), do: {:ok, Observability.get_provider!(id)}
  def get_observability_provider(%{name: n}, _) when is_binary(n), do: {:ok, Observability.get_provider_by_name!(n)}

  def list_observability_providers(args, _) do
    ObservabilityProvider.ordered()
    |> paginate(args)
  end

  def get_observability_webhook(%{id: id}, _) when is_binary(id), do: {:ok, Observability.get_webhook!(id)}
  def get_observability_webhook(%{name: n}, _) when is_binary(n), do: {:ok, Observability.get_webhook_by_name!(n)}

  def list_observability_webhooks(args, %{context: %{current_user: user}}) do
    ObservabilityWebhook.for_user(user)
    |> ObservabilityWebhook.ordered()
    |> paginate(args)
  end

  def list_alerts(parent, args, _) do
    for_parent(parent)
    |> maybe_search(Alert, args)
    |> alert_filters(args)
    |> alert_order(args)
    |> paginate_with_total(args)
  end

  def get_alert(%{id: id}, %{context: %{current_user: user}}),
    do: Observability.get_alert(id, user)

  def alert_readable_parents(%Alert{} = alert, _, %{context: %{current_user: %User{} = user}}),
    do: {:ok, Observability.readable_parents(alert, user)}
  def alert_readable_parents(_, _, _), do: {:ok, []}

  def alert_value(%Alert{type: :grafana} = alert, _, _), do: {:ok, Grafana.value(alert)}
  def alert_value(_, _, _), do: {:ok, nil}

  def alert_silence_url(%Alert{type: :grafana} = alert, _, _), do: {:ok, Grafana.silence_url(alert)}
  def alert_silence_url(_, _, _), do: {:ok, nil}

  def alert_counts(%Workbench{id: id}, _, _) do
    alerts = Alert.for_workbench(id)

    {:ok, %{
      types: Console.Repo.all(Alert.count_by_type(alerts)),
      severities: Console.Repo.all(Alert.count_by_severity(alerts))
    }}
  end

  defp alert_filters(query, args) do
    Enum.reduce(args, query, fn
      {:types, t}, q when is_list(t) -> Alert.for_types(q, t)
      {:severities, s}, q when is_list(s) -> Alert.for_severities(q, s)
      _, q -> q
    end)
  end

  defp alert_order(query, args), do: Alert.sorted(query, Map.get(args, :sort), Map.get(args, :direction) || :desc)

  def upsert_observability_provider(%{attributes: attrs}, %{context: %{current_user: user}}),
    do: Observability.upsert_provider(attrs, user)

  def delete_observability_provider(%{id: id}, %{context: %{current_user: user}}),
    do: Observability.delete_provider(id, user)

  def upsert_observability_webhook(%{attributes: attrs}, %{context: %{current_user: user}}),
    do: Observability.upsert_webhook(attrs, user)

  def delete_observability_webhook(%{id: id}, %{context: %{current_user: user}}),
    do: Observability.delete_webhook(id, user)

  def create_alert_resolution(%{id: id, attributes: attrs}, %{context: %{current_user: user}}),
    do: Observability.set_resolution(attrs, id, user)

  def heat_map(%Cluster{} = cluster, args, _), do: Observability.heat_map(cluster, args[:flavor])
  def heat_map(%Service{} = service, args, _), do: Observability.heat_map(service, args[:flavor])

  def noisy_neighbors(%Cluster{} = cluster, _args, _), do: Observability.noisy_neighbors(cluster)

  def kubernetes_metrics(
    %Cluster{} = cluster,
    %{group: group, version: version, kind: kind, name: name, namespace: namespace} = args,
    %{context: %{current_user: user}} = info
  ) do
    Console.Deployments.Clusters.control_plane(cluster, user)
    |> Kube.Utils.save_kubeconfig()

    pkind = Console.GraphQl.Resolvers.Kubernetes.get_kind(cluster, group, version, kind)
    path  = Kube.Client.Base.path(group, version, pkind, namespace, name)

    with {:ok, _} <- Kube.Client.raw(path) do
      {start, stop, step} = prom_args(args)
      %ServiceComponent{
        group: group,
        version: version,
        kind: kind,
        name: name,
        namespace: namespace,
        service: %Service{cluster: cluster}
      }
      |> Observability.query(start, stop, step, selected(info))
    end
  end

  def pod_metrics(%{metadata: %{namespace: ns, name: name}}, args, %{context: %{kube_cluster: %Cluster{} = cluster}} = info),
    do: pod_metrics(cluster, ns, name, args, info)
  def pod_metrics(%{metadata: %{namespace: ns, name: name}}, args, %{context: %{cluster: %Cluster{} = cluster}} = info),
    do: pod_metrics(cluster, ns, name, args, info)
  def pod_metrics(_, _, _), do: {:error, "pod metrics require a cluster or service scoped pod query"}

  defp pod_metrics(cluster, ns, name, args, info) do
    {start, stop, step} = prom_args(args)
    Observability.query({:pod, cluster, ns, name}, start, stop, step, selected(info))
  end

  def cluster_usage_metrics(%Cluster{} = cluster, args, info) do
    {start, stop, step} = prom_args(args)
    Observability.query({:usage, cluster, args[:group_by] || :cluster, selected(info)}, start, stop, step)
  end

  def service_usage_metrics(%Service{} = service, args, info) do
    {start, stop, step} = prom_args(args)
    Observability.query({:usage, service, args[:group_by] || :service, selected(info)}, start, stop, step)
  end

  # node names are interpolated straight into promql, so anything that isn't a valid
  # kubernetes node name (a DNS-1123 subdomain) is rejected before querying
  @node_name ~r/^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$/

  def node_usage_metrics(%Cluster{} = cluster, %{node: node} = args, info) do
    case String.match?(node, @node_name) do
      true ->
        {start, stop, step} = prom_args(args)
        Observability.query({:node_usage, cluster, node, args[:group_by] || :node, selected(info)}, start, stop, step)
      false -> {:error, "invalid node name #{inspect(node)}"}
    end
  end

  def metrics(%Cluster{} = cluster, %{node: node} = args, info) when is_binary(node) do
    {start, stop, step} = prom_args(args)
    Observability.query({cluster, node}, start, stop, step, selected(info))
  end

  def metrics(%Cluster{} = cluster, args, info) do
    {start, stop, step} = prom_args(args)
    Observability.query(cluster, start, stop, step, selected(info))
  end

  def metrics(%Service{id: id}, %{component_id: comp_id} = args, info) when is_binary(comp_id) do
    {start, stop, step} = prom_args(args)
    case Services.get_service_component!(comp_id) do
      %ServiceComponent{service_id: ^id} = comp ->
        Observability.query(comp, start, stop, step, selected(info))
      _ -> {:error, "component with id #{comp_id} not found"}
    end
  end

  def metrics(%Service{} = service, args, info) do
    {start, stop, step} = prom_args(args)
    Observability.query(service, start, stop, step, selected(info))
  end

  # each metric is its own prometheus range query, so only run the ones actually selected
  defp selected(info), do: Enum.map(Absinthe.Resolution.project(info), & &1.schema_node.identifier)

  def cluster_logs(cluster, %{query: query} = args, _) do
    with_client(:loki, fn ->
      {start, end_ts} = timestamps(args)
      add_label(query, %{name: "cluster", value: cluster.handle})
      |> ObsSvc.get_logs(end_ts, start, args[:limit])
    end)
  end

  def service_logs(service, %{query: query} = args, _) do
    with_client(:loki, fn ->
      service = Console.Repo.preload(service, [:cluster])

      {start, end_ts} = timestamps(args)
      add_label(query, %{name: "namespace", value: service.namespace})
      |> add_label(%{name: "cluster", value: service.cluster.handle})
      |> ObsSvc.get_logs(end_ts, start, args[:limit])
    end)
  end

  defp add_label(%{labels: labels} = query, label), do: %{query | labels: [label | labels]}

  defp timestamps(args) do
    now    = Timex.now()
    start  = (args[:start] || ts(now)) / @nano
    end_ts = (args[:end] || ((start - @default_offset) * @nano)) / @nano
    {start, end_ts}
  end

  def ts(ts), do: Timex.to_unix(ts) * @nano

  defp with_client(client, closure) do
    with %DeploymentSettings{} = settings <- Settings.fetch(),
         %DeploymentSettings.Connection{} = conn <- find(settings, client),
         _ <- ObsSvc.put_connection(client, conn) do
      closure.()
    else
      _ -> {:error, "Observability settings for #{client} not configured"}
    end
  end

  defp find(%DeploymentSettings{loki_connection: loki}, :loki), do: loki
  defp find(%DeploymentSettings{prometheus_connection: prometheus}, :prometheus), do: prometheus
  defp find(_, _), do: nil

  defp for_parent(%Service{id: id}), do: Alert.for_service(id)
  defp for_parent(%Cluster{id: id}), do: Alert.for_cluster(id)
  defp for_parent(%Project{id: id}), do: Alert.for_project(id)
  defp for_parent(%Workbench{id: id}), do: Alert.for_workbench(id)

  def get_monitor(%{id: id}, %{context: %{current_user: user}}),
    do: Observability.get_monitor!(id) |> allow(user, :read)

  def monitor_preview(%Monitor{} = monitor, _, %{context: %{current_user: user}}) do
    case allow(monitor, user, :read) do
      {:ok, monitor} -> Observability.preview_monitor(monitor)
      error -> error
    end
  end

  def get_dashboard(%{id: id}, %{context: %{current_user: user}}),
    do: Observability.get_dashboard!(id) |> allow(user, :read)

  def dashboard_graph(
        %Dashboard{} = dashboard,
        %{identifier: identifier, input: input, time_range: time_range},
        %{context: %{current_user: user}}
      ),
      do: DashboardRuntime.graph(dashboard, identifier, input, time_range, user)

  def dashboard_graph_metrics(%{series: series}, _, _) when is_list(series),
    do: {:ok, Metrics.flatten_series(series)}
  def dashboard_graph_metrics(result, _, _), do: {:ok, Map.get(result, :metrics)}

  def dashboard_input(
        %Dashboard{} = dashboard,
        %{identifier: identifier, input: input, time_range: time_range},
        %{context: %{current_user: user}}
      ),
      do: DashboardRuntime.input(dashboard, identifier, input, time_range, user)

  def public_dashboard(%{public_id: public_id}, _) do
    case Observability.get_dashboard_by_public_id(public_id) do
      %Dashboard{} = dashboard -> {:ok, dashboard}
      nil -> {:error, "not found"}
    end
  end

  def public_dashboard_graph(
        %Dashboard{public_id: public_id} = dashboard,
        %{identifier: identifier, time_range: time_range},
        _
      ) do
    limit = Application.get_env(:console, :public_dashboard_rate_limit, 300)

    # rate limit errors are treated as a deny so a broken backend can't be used to bypass the limit
    case Hammer.check_rate("public_dashboard:#{public_id}", 60_000, limit) do
      {:allow, _} -> run_public_graph(dashboard, identifier, time_range)
      _ -> {:error, "rate limited"}
    end
  end

  defp run_public_graph(dashboard, identifier, time_range) do
    case DashboardRuntime.public_graph(dashboard, identifier, time_range) do
      {:error, error} ->
        Logger.warning("public dashboard #{dashboard.id} graph #{identifier} failed: #{inspect(error)}")
        {:error, public_graph_error(error)}
      result -> result
    end
  end

  @public_range_errors ["invalid time range", "time range end must be after start", "time range cannot exceed 30 days"]

  # anonymous viewers only get a fixed error vocabulary, since tool and upstream errors can leak
  # internal tool names, datasource queries or backend hosts
  defp public_graph_error(error) when error in @public_range_errors, do: error
  defp public_graph_error(error) when is_binary(error) do
    if error =~ ~r/^(tool .+ (not found|is governed by workbench policies)|graph .+ (not found|does not have a datasource))/,
      do: "not available on public dashboards",
      else: "failed to load data"
  end
  defp public_graph_error(_), do: "failed to load data"

  def list_dashboards(%Workbench{id: workbench_id}, args, _) do
    Dashboard.for_workbench(workbench_id)
    |> maybe_search(Dashboard, args)
    |> Dashboard.ordered()
    |> paginate(args)
  end

  def create_dashboard(%{attributes: attrs}, %{context: %{current_user: user}}),
    do: Observability.create_dashboard(attrs, user)

  def update_dashboard(%{id: id, attributes: attrs}, %{context: %{current_user: user}}),
    do: Observability.update_dashboard(attrs, id, user)

  def share_dashboard(%{id: id, shared: shared}, %{context: %{current_user: user}}),
    do: Observability.share_dashboard(id, shared, user)

  def delete_dashboard(%{id: id}, %{context: %{current_user: user}}),
    do: Observability.delete_dashboard(id, user)

  def list_monitors(%Service{id: id}, args, _) do
    Monitor.for_service(id)
    |> maybe_search(Monitor, args)
    |> Monitor.ordered()
    |> paginate(args)
  end

  def list_monitors(%Workbench{id: id}, args, _) do
    Monitor.for_workbench(id)
    |> maybe_search(Monitor, args)
    |> Monitor.ordered(asc: :name, asc: :id)
    |> paginate(args)
  end

  def create_monitor(%{attributes: attrs}, %{context: %{current_user: user}}),
    do: Observability.create_monitor(attrs, user)

  def update_monitor(%{id: id, attributes: attrs}, %{context: %{current_user: user}}),
    do: Observability.update_monitor(attrs, id, user)

  def delete_monitor(%{id: id}, %{context: %{current_user: user}}),
    do: Observability.delete_monitor(id, user)
end
