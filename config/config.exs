import Config

# Trace exporting is enabled at runtime only when an OTLP endpoint is supplied.
# Keeping the exporter disabled by default avoids adding export overhead to local
# and test environments while still allowing the release to bootstrap handlers.
config :opentelemetry,
  traces_exporter: :none

config :console,
  ecto_repos: [Console.Repo],
  socket: :forge_socket

config :piazza_core,
  repos: [Console.Repo]

config :botanist,
  ecto_repo: Console.Repo

config :piazza_core,
  shutdown_delay: 60 * 1000

config :console, :oidc_providers, []
config :console,
    plural_login: false

config :console, ConsoleWeb.Endpoint,
  # adapter: Bandit.PhoenixAdapter,
  url: [host: "localhost"],
  secret_key_base: "1rkd5+lxJbdTadyxW7qF/n1fNzKPV010PKf8SEGmUrXwMw0iAZyoyZgWEwr6nmCJ",
  render_errors: [view: ConsoleWeb.ErrorView, accepts: ~w(html json)],
  pubsub_server: Console.PubSub,
  server: true

or_nil = fn
  {:ok, v} -> v
  _ -> nil
end

config :console,
  secret_store: Console.Deployments.Secrets.Database,
  revision_history_limit: 20,
  prometheus: "prometheus",
  loki: "loki",
  git_user_name: "plural",
  git_user_email: "bot@plural.sh",
  cloudquery_host: "console-cloud-query:9192",
  forge_url: "https://forge.piazza.app/gql",
  plural_url: "https://app.plural.sh/gql",
  url: "https://my.plural.console",
  ext_url: "https://my.plural.console",
  webhook_url: "https://my.plural.console",
  incoming_webhook: "https://some.piazza.webhook",
  github_raw_url: "https://raw.githubusercontent.com",
  plrl_assets_url: "https://assets.plural.sh",
  cluster_name: "default",
  git_commit: "abd132",
  git_askpass: "bin/.git-askpass",
  ssh_askpass: "bin/.ssh-askpass",
  provider: :aws,
  audit_expiry: 30,
  admin_emails: [],
  cloud: false,
  ai_proxy_url: "http://ai-proxy.ai-proxy:8000",
  ai_billing_interval: :timer.minutes(1),
  ai_billing_benchmark: "openai:gpt-5.6-terra",
  groups_whitelist: nil,
  jit_max_duration: "1h",
  chunk_size: 1024 * 10,
  sidecar_token: "example",
  sidecar_token_path: "./secrets",
  cache_adapter: Console.Cache,
  local_cache: Console.LocalCache,
  multilevel_cache: Console.MultilevelCache,
  version: Mix.Project.config[:version],
  kas_dns: "https://kas.example.com",
  qps: 1_000,
  tarball_qps: 100,
  max_request_body_length: 100_000_000,
  cache_agent_qps: 50,
  cache_agent_queue_limit: 50,
  cache_agent_queue_shed: 5,
  nowatchers: false,
  default_project_name: "default",
  prom_plugins: [Console.Prom.Plugin],
  cloudquery: false,
  pseudofs: nil,
  devbox_control: Console.Devboxes.Control.Grpc,
  kas_devbox_grpc_addr: nil,
  kas_devbox_secret: nil,
  kas_devbox_stream_url: nil,
  devbox_stream_token_key: nil,
  jwt_pub_key: or_nil.(File.read("config/pubkey.pem")),
  oidc_sync: :upsert,
  refresh_token_expiry: "7d",
  workbench_default: false,
  healthmap_cluster_count: 1000,
  qove_key: nil,
  cloud_override: "ignore",
  details: %{}

config :console, :ai_defaults,
  openai: %{
    model: "gpt-5.6-luna",
    tool_model: "gpt-5.6-terra",
    embedding_model: "text-embedding-3-large",
    decision_model: "gpt-6-luna",
    proxy_models: ["gpt-5.4", "gpt-5.4-mini"]
  },
  xai: %{
    model: "grok-4.5",
    tool_model: "grok-4.5"
  },
  azure: %{
    model: "gpt-5.4-mini",
    tool_model: "gpt-5.4",
    embedding_model: "text-embedding-3-large"
  },
  vertex: %{
    model: "claude-haiku-5-5",
    tool_model: "claude-sonnet-5-5",
    embedding_model: "gemini-embedding-001"
  },
  anthropic: %{
    model: "claude-haiku-5-5",
    tool_model: "claude-sonnet-5-5"
  },
  bedrock: %{
    model: "anthropic.claude-haiku-5-5",
    tool_model: "anthropic.claude-sonnet-5-5",
    embedding_model: "cohere.embed-english-v3"
  },
  ollama: %{},
  nexus: %{}

config :logger, :console,
  format: "$time $metadata[$level] $message\n",
  metadata: [:request_id]

# anubis' per-category `:logging` levels are overridden by hardcoded warning/error levels and by
# remote servers' own log notifications, so this is the only effective way to quiet it
config :anubis_mcp,
  log: false,
  # overridden at runtime from the endpoint's secret_key_base (rel/runtime.exs)
  request_state_secret: "dev-and-test-only-anubis-request-state-secret"

config :phoenix, :json_library, Console.JSON

config :console, Console.Guardian,
  ttl: {30, :minutes},
  issuer: "console",
  # signed with the asymmetric keys of Console.JWT.Keys, the first of these being what a header says, and HS512 is only
  # ever checked with the legacy secret below, see Console.JWT.SecretFetcher
  allowed_algos: ["RS256", "HS512"],
  secret_fetcher: Console.JWT.SecretFetcher,
  secret_key: "console_secret" # the legacy hmac secret, overwritten in release config

config :console, Console.Repo,
  types: Console.PostgrexTypes,
  migration_timestamps: [type: :utc_datetime_usec]

config :tzdata, :autoupdate, :disabled

config :kazan, :server, :in_cluster

config :ra,
  data_dir: Path.join([Path.dirname(__DIR__), "priv", "data"]) |> String.to_charlist(),
  wal_max_entries: 2000, # we don't need a ton here
  wal_max_size_bytes: 100_000

config :console,
  replicas: 1,
  nodes: [],
  watchers: [],
  optional_watchers: [
    Console.Watchers.Application,
    Console.Watchers.Postgres,
    Console.Watchers.Pod
  ]

config :porcelain, driver: Porcelain.Driver.Basic

config :http_stream, adapter: HTTPStream.Adapter.HTTPoison

config :console, Console.PartitionedCache,
  primary: [
    gc_interval: :timer.hours(2),
    backend: :shards,
    partitions: 2,
    allocated_memory: 1000 * 1000 * 500
  ]

config :console, Console.MultilevelCache,
  model: :inclusive,
  levels: [
    {
      Console.MultilevelCache.L1,
      gc_interval: :timer.hours(12),
      backend: :shards,
      partitions: 2,
      allocated_memory: 1000 * 1000 * 100
    },
    {
      Console.MultilevelCache.L2,
      primary: [
        gc_interval: :timer.hours(12),
        backend: :shards,
        partitions: 2,
        allocated_memory: 1000 * 1000 * 200
      ]
    }
  ]

config :console, Console.Cron.Scheduler,
  # overlap: false,
  jobs: [{"* * * * *", {Console.Cron.Jobs, :noop, []}}]

config :console, :login_link, []

config :hammer,
  backend: {Hammer.Backend.ETS, [expiry_ms: 60_000 * 60 * 4,
                                 cleanup_interval_ms: 60_000 * 10]}

config :tzdata, :autoupdate, :disabled

config :console, Console.Mailer,
  adapter: Swoosh.Adapters.SMTP

# We only use SMTP, so disable the API client to avoid hackney deprecation warnings.
config :swoosh, :api_client, false

config :console, Console.PromEx,
  disabled: false,
  manual_metrics_start_delay: :no_delay,
  drop_metrics_groups: [],
  grafana: :disabled,
  metrics_server: :disabled,
  # each scrape already flushes the buffered metrics and defers this flush, which renders and
  # discards the whole export, so it should only run if scrapes stop
  ets_flush_interval: :timer.minutes(2),
  version: "0.11.0"

config :console, :ttls,
  helm: :timer.minutes(30),
  cluster_metrics: :timer.hours(6)

config :console, Console.Services.OIDC.Hydra,
  hydra_admin: "http://plural-hydra-admin:4445/admin",
  hydra_public: "http://plural-hydra-public:4444"

config :phoenix, :filter_parameters, {:keep, ~w(id format)}

config :reverse_proxy_plug, :http_client, ReverseProxyPlug.HTTPClient.Adapters.Req

config :sentry,
  environment_name: Mix.env(),
  enable_source_code_context: true,
  before_send: {Console.Sentry, :filter_non_500},
  root_source_code_paths: [File.cwd!()],
  tags: %{"plrl.flow": "console"}

config :kazan, :httpoison_options,
  hackney: [pool: :kazan_pool]

config :kazan, json_library: Console.JSON

config :req_llm,
  json_library: Console.JSON,
  receive_timeout: :timer.minutes(3),
  finch: [
    name: ReqLLM.Finch,
    pools: %{
      :default => [
        protocols: [:http1],
        size: 10,
        count: 100,
        pool_max_idle_time: :infinity,
        conn_max_idle_time: :timer.seconds(360)
      ]
    }
  ]

# config :rustler_precompiled, :force_build, tiktoken: true

import_config "#{Mix.env()}.exs"
