defmodule Console.Application do
  use Application
  alias Console.Services.OAuth

  @env Mix.env()

  def start(_type, _args) do
    :logger.add_handler(:sentry_logger, Sentry.LoggerHandler, %{
      config: %{metadata: [:file, :line]}
    })

    Console.Otel.Tracing.setup()

    children = [
      %{
        id: :pg,
        start: {:pg, :start_link, []}
      },
      Console.Repo,
      {Phoenix.PubSub, [name: Console.PubSub, adapter: Phoenix.PubSub.PG2]},
      Console.Cache,
      Console.ReplicatedCache,
      Console.MultilevelCache,
      Console.TestCache,
      Console.LocalCache,
      Supervisor.child_spec({Task, &Console.Utils.RegistryGuard.privately_hosted?/0}, id: :hosting_lookup),
      {DNSCluster, query: Application.get_env(:console, :dns_cluster_query) || :ignore},
      {Task.Supervisor, name: Console.AI.TaskSupervisor},
      {Task.Supervisor, name: Console.Cron.TaskSupervisor},
      {Task.Supervisor, name: Console.Devboxes.TaskSupervisor},
      Console.AI.Workbench.SandboxPool,
      {Registry, [keys: :unique, name: Console.Buffer.Base.registry()]},
      {Registry, [keys: :unique, name: Console.Deployments.Git.Agent.registry()]},
      {Registry, [keys: :unique, name: Console.Deployments.Pipelines.Supervisor.registry()]},
      {Registry, [keys: :unique, name: Console.Deployments.Stacks.Worker.registry()]},
      {Registry, [keys: :unique, name: Console.Deployments.Helm.Agent.registry()]},
      {Registry, [keys: :unique, name: Console.AI.MCP.Agent.registry()]},
      {Registry, [keys: :unique, name: Console.AI.Workbench.MCP.Clients.registry()]},
      {Registry, [keys: :unique, name: Console.AI.Agents]},
      {Finch, name: Anubis.Finch},
      :hackney_pool.child_spec(:ai_pool, [max_connections: 100, max_per_host: 100]),
      :hackney_pool.child_spec(:kazan_pool, [max_connections: 100, max_per_host: 100]),
      Console.Bootstrapper,
      # the transport is driven by ConsoleWeb.Plugs.WorkbenchMCP off our own router, so it
      # needs to be up regardless of whether anubis thinks an http server is running.
      # Registry.PG publishes session pids over the erlang cluster so a tool call can
      # land on a different console pod than initialize without 404ing.
      {Console.AI.Workbench.MCP.Server,
        transport: {:streamable_http, start: true},
        registry: {Anubis.Server.Registry.PG, []},
        request_timeout: ConsoleWeb.Plugs.WorkbenchMCP.request_timeout()},
      ConsoleWeb.Endpoint,
      Console.Deployments.Git.Supervisor,
      Console.Deployments.Stacks.Supervisor,
      Console.Deployments.Helm.Server,
      Console.Deployments.Pipelines.Supervisor,
      Console.Deployments.Helm.Supervisor,
      Console.Deployments.Local.Server,
    ] ++ cloud_query_client(@env) ++ pseudofs_client(@env) ++ devbox_control_client(@env) ++ [
      {GRPC.Server.Supervisor,
        endpoint: Console.GRPC.Endpoint,
        port: 50051,
        start_server: Console.conf(:initialize)
      },
      Console.Plural.Config,
      Console.Features,
      Console.Cron.Scheduler,
      Console.Buffers.ClusterAudit,
      Console.Buffers.PolicyEvaluation,
      Console.AI.Vector.Buffer,
      Console.Prom.Meter,
      Console.AI.Billing.Buffer,
      Console.AI.Agents.Supervisor,
      Console.AI.MCP.Supervisor,
      Console.AI.Workbench.MCP.Clients,
      Console.Deployments.Deprecations.Table,
      Console.Deployments.Compatibilities.Table,
      Console.Deployments.KubeVersions.Table,
      Console.Deployments.Compatibilities.CloudAddOns,
      Console.Buffers.Supervisor,
      {Absinthe.Subscription, ConsoleWeb.Endpoint},
      Console.Devboxes.DeltaPublisher,
      Console.Cached.Supervisor,
      Console.Plural.Pinger,
      Console.Otel.MetricsExporter,
      Console.AI.GothManager,
      Console.PromEx,
      Console.Chat.Supervisor,
    ] ++ consumers()
      ++ oidc_providers()
      ++ [Piazza.GracefulShutdown]

    opts = [strategy: :one_for_one, name: Console.Supervisor]
    Supervisor.start_link(children, opts)
  end

  def config_change(changed, _new, removed) do
    ConsoleWeb.Endpoint.config_change(changed, removed)
    :ok
  end

  @doc false
  def cloud_query_client(env, enabled \\ Console.conf(:cloudquery, false))
  def cloud_query_client(:test, _), do: []
  def cloud_query_client(_, false), do: []

  def cloud_query_client(_, true) do
    [
      {GRPC.Client.Connection,
        name: CloudQuery.Client,
        target: Console.conf(:cloudquery_host),
        adapter: CloudQuery.Client.adapter(),
        adapter_opts: CloudQuery.Client.adapter_opts(),
        interceptors: CloudQuery.Client.interceptors()
      }
    ]
  end

  @doc false
  def pseudofs_client(env, target \\ Console.conf(:pseudofs))
  def pseudofs_client(:test, _), do: []
  def pseudofs_client(_, target) when is_binary(target) do
    [
      {GRPC.Client.Connection,
        name: Console.PseudoFS.Client,
        target: target,
        adapter: Console.PseudoFS.Client.adapter(),
        adapter_opts: Console.PseudoFS.Client.adapter_opts()
      }
    ]
  end
  def pseudofs_client(_, _), do: []

  @doc false
  def devbox_control_client(env, target \\ Console.conf(:kas_devbox_grpc_addr))
  def devbox_control_client(:test, _), do: []
  def devbox_control_client(_, target), do: Console.Devboxes.Control.Grpc.child_specs(target)

  defp consumers(), do: Console.conf(:consumers) || []

  defp oidc_providers() do
    case OAuth.issuer() do
      iss when is_binary(iss) ->
        [
          {
            Oidcc.ProviderConfiguration.Worker,
            %{
              issuer: iss,
              name: OAuth.name(),
              provider_configuration_opts: %{quirks: OAuth.provider_quirks()},
              backoff_type: :exponential
            }
          }
        ]
      _ -> []
    end
  end
end
