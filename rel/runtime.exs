import Config
import System, only: [get_env: 1, get_env: 2]
import Console, only: [is_set: 1]

# Core secrets resolve from the cloud secret store when it's opted into (SECRET_STORE_ENABLED), falling back to the
# k8s-backed env.  Failing to fetch the store crashes boot.
Console.SecretStore.load!()
secret = &Console.SecretStore.get/1

# the release cookie is read from env before the vm boots, so a store managed cookie has to be applied once it's loaded,
# and persisted for env.sh so remote/rpc shells in the pod use it too, unless remote shells are disabled with
# SECRET_STORE_REMOTE_SHELL=false.  Only a store provided cookie is applied.
with true <- Node.alive?(),
     cookie when is_binary(cookie) <- Console.SecretStore.stored("ERLANG_COOKIE") do
  Node.set_cookie(String.to_atom(cookie))
  Console.SecretStore.share_cookie(cookie)
end

case {get_env("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"), get_env("OTEL_EXPORTER_OTLP_ENDPOINT")} do
  {endpoint, _} when is_binary(endpoint) and byte_size(endpoint) > 0 ->
    config :opentelemetry,
      span_processor: :batch,
      traces_exporter: :otlp

    config :opentelemetry_exporter,
      otlp_protocol: :http_protobuf,
      otlp_traces_endpoint: endpoint

  {_, endpoint} when is_binary(endpoint) and byte_size(endpoint) > 0 ->
    config :opentelemetry,
      span_processor: :batch,
      traces_exporter: :otlp

    config :opentelemetry_exporter,
      otlp_protocol: :http_protobuf,
      otlp_endpoint: endpoint

  _ ->
    :ok
end

config :console, Console.LocalRepo,
  adapter: Ecto.Adapters.SQLite3,
  database: "/tmp/sqlite/local.db"

config :arc,
  storage: Arc.Storage.GCS,
  bucket: get_env("GCS_BUCKET")

config :console,
  git_commit: get_env("GIT_COMMIT")

config :piazza_core, aes_key: secret.("AES_KEY")

if secret.("PLURAL_CLIENT_ID") do
  config :console,
    plural_login: true

  config :console, :oidc_providers,
    plural: [
      discovery_document_uri: secret.("PLURAL_DISCOVERY_URL") || "https://oidc.plural.sh/.well-known/openid-configuration",
      client_id: secret.("PLURAL_CLIENT_ID"),
      client_secret: secret.("PLURAL_CLIENT_SECRET") || :unauthenticated,
      redirect_uri: "https://#{get_env("HOST")}/oauth/callback",
      response_type: "code",
      pkce_enabled: secret.("OIDC_PKCE_ENABLED") == "true",
      scope: "openid"
    ]
end

if secret.("OIDC_CLIENT_ID") do
  config :console,
    plural_login: true,
    oidc_login: true

  config :openid_connect, refresh: 2 * 60 * 1000

  config :console, :oidc_providers,
    plural: [
      discovery_document_uri: secret.("OIDC_DISCOVERY_URL"),
      client_id: secret.("OIDC_CLIENT_ID"),
      client_secret: secret.("OIDC_CLIENT_SECRET"),
      client_private_key: secret.("OIDC_CLIENT_PRIVATE_KEY"),
      client_key_id: secret.("OIDC_CLIENT_KEY_ID"),
      client_assertion_audience: secret.("OIDC_CLIENT_ASSERTION_AUDIENCE"),
      auth_method: secret.("OIDC_AUTH_METHOD"),
      redirect_uri: "https://#{get_env("HOST")}/oauth/callback",
      response_type: "code",
      pkce_enabled: secret.("OIDC_PKCE_ENABLED") == "true",
      scope: secret.("OIDC_SCOPES") || "openid email",
      userinfo: secret.("OIDC_USERINFO") == "true"
    ]
end

if get_env("PROMETHEUS_HOST") do
  config :console, :prometheus, get_env("PROMETHEUS_HOST")
end

if get_env("LOKI_HOST") do
  config :console, :loki, get_env("LOKI_HOST")
end

if get_env("CONSOLE_LICENSE_KEY") do
  config :console, :license_key, get_env("CONSOLE_LICENSE_KEY")
end

if get_env("GRAFANA_TENANT") do
  config :console, :grafana_tenant, get_env("GRAFANA_TENANT")
end

if get_env("CONSOLE_QPS") do
  config :console, :qps, String.to_integer(get_env("CONSOLE_QPS"))
end

if get_env("CONSOLE_TARBALL_QPS") do
  config :console, :tarball_qps, String.to_integer(get_env("CONSOLE_TARBALL_QPS"))
end

if get_env("CONSOLE_MAX_REQUEST_BODY_LENGTH") do
  config :console, :max_request_body_length, String.to_integer(get_env("CONSOLE_MAX_REQUEST_BODY_LENGTH"))
end

if get_env("CONSOLE_CACHE_AGENT_QPS") do
  config :console, :cache_agent_qps, String.to_integer(get_env("CONSOLE_CACHE_AGENT_QPS"))
end

if get_env("CONSOLE_CACHE_AGENT_QUEUE_LIMIT") do
  config :console, :cache_agent_queue_limit, String.to_integer(get_env("CONSOLE_CACHE_AGENT_QUEUE_LIMIT"))
end

if get_env("CONSOLE_HEALTHMAP_CLUSTER_COUNT") do
  config :console, :healthmap_cluster_count, String.to_integer(get_env("CONSOLE_HEALTHMAP_CLUSTER_COUNT"))
end

if get_env("CONSOLE_VERSION") do
  config :console, :version, get_env("CONSOLE_VERSION")
end

config :elixir, :ansi_enabled, true

config :ra,
  data_dir: ~c"/data/ra"

config :piazza_core,
  repos: [Console.Repo]

config :botanist,
  ecto_repo: Console.Repo

replicas = get_env("REPLICAS", "1") |> String.to_integer()

config :console,
  replicas: replicas

config :console, :dns_cluster_query, System.get_env("DNS_CLUSTER_QUERY", "console-headless.#{get_env("NAMESPACE") || "plrl-console"}")

config :console, Console.Guardian,
  issuer: get_env("HOST"),
  # the secret jwts were signed with before they had keys, only for as long as those are still accepted
  secret_key: secret.("JWT_SECRET")

# whether jwts signed with JWT_SECRET are still accepted.  They're all minted with keys now and expire within hours, so once
# a deploy has gone by this can be turned off, and JWT_SECRET removed
config :console, :jwt_legacy_hmac, get_env("JWT_LEGACY_HMAC") not in ["false", "0"]

[_ | rest] = get_env("HOST") |> String.split(".")

endpoint_tls =
  case {get_env("CONSOLE_TLS_CERT_FILE"), get_env("CONSOLE_TLS_KEY_FILE")} do
    {nil, nil} ->
      []

    {cert_file, key_file}
    when is_binary(cert_file) and byte_size(cert_file) > 0 and is_binary(key_file) and
           byte_size(key_file) > 0 ->
      [
        http: false,
        https: [
          port: 4000,
          certfile: cert_file,
          keyfile: key_file,
          cipher_suite: :strong
        ]
      ]

    _ ->
      raise "CONSOLE_TLS_CERT_FILE and CONSOLE_TLS_KEY_FILE must both be set to enable HTTPS"
  end

endpoint_url =
  case endpoint_tls do
    [] -> [host: get_env("HOST"), port: 80]
    _ -> [scheme: "https", host: get_env("HOST"), port: 443]
  end

secret_key_base = Console.secret_key_base(secret.("SECRET_KEY_BASE"), secret.("JWT_SECRET"))

# signs the requestState a stateless MCP client echoes when it answers an approval (see Console.AI.Workbench.MCP.Server)
config :anubis_mcp, request_state_secret: :crypto.mac(:hmac, :sha256, secret_key_base, "anubis-mcp-request-state")

config :console, ConsoleWeb.Endpoint,
  Keyword.merge(
    [
      url: endpoint_url,
      secret_key_base: secret_key_base,
      check_origin: [
        "//#{get_env("HOST")}",
        "//#{get_env("EXT_HOST") || get_env("HOST")}",
        "//#{get_env("WEBHOOK_HOST") || get_env("HOST")}",
        "//console"
      ]
    ],
    endpoint_tls
  )

provider = case get_env("PROVIDER") do
  "google" -> :gcp
  "gcp" -> :gcp
  "aws" -> :aws
  "azure" -> :azure
  "equinix" -> :equinix
  _ -> :kubernetes
end

if provider != :gcp do
  config :goth, disabled: true
end

pool_size =
  with size when is_binary(size) and byte_size(size) > 0 <- get_env("DB_POOL_SIZE"),
       {val, _} <- Integer.parse(size) do
    val
  else
    _ -> 50
  end

ssl_opts = case {get_env("PGROOTSSLCERT"), get_env("DB_CLOUD_PROVIDER")} do
  {_, "aws"} -> Console.Repo.rds_ssl_opts(:aws, secret.("POSTGRES_URL"))
  {_, "azure"} -> Console.Repo.rds_ssl_opts(:azure, secret.("POSTGRES_URL"))
  {cert, _} when is_binary(cert) and byte_size(cert) > 0 -> [cacertfile: cert]
  _ -> [verify: :verify_none]
end

if secret.("POSTGRES_URL") do
  config :console, Console.Repo,
    url: secret.("POSTGRES_URL"),
    ssl: String.to_existing_atom(get_env("DBSSL") || "true"),
    ssl_opts: ssl_opts,
    pool_size: pool_size
else
  config :console, Console.Repo,
    database: get_env("POSTGRES_DB") || "console",
    username: get_env("POSTGRES_USER") || "console",
    password: secret.("POSTGRES_PASSWORD"),
    hostname: get_env("DBHOST") || "console-postgresql",
    ssl: String.to_existing_atom(get_env("DBSSL") || "false"),
    ssl_opts: ssl_opts,
    pool_size: pool_size
end

if get_env("DB_POOL_TARGET") do
  config :console, Console.Repo,
    pool_target: String.to_integer(get_env("DB_POOL_TARGET"))
end

if get_env("CONSOLE_RDS_IAM_AUTH") == "true" do
  config :console, Console.Repo,
    stacktrace: true,
    show_sensitive_data_on_connection_error: true,
    configure: {Console.Repo, :configure_iam_authentication, [get_env("CONSOLE_AWS_REGION") || get_env("AWS_REGION")]}
end

git_url = get_env("GIT_URL")

add_https = fn
  "https://" <> _ = url -> url
  url -> "https://#{url}"
end

config :console,
  workspace_root: "/root",
  cloudquery_host: get_env("CONSOLE_CLOUDQUERY_HOST") || "console-cloud-query.#{get_env("NAMESPACE")}:9192",
  git_askpass: "/opt/app/bin/.git-askpass",
  ssh_askpass: "/opt/app/bin/.ssh-askpass",
  git_url: get_env("GIT_URL"),
  branch: get_env("BRANCH_NAME") || "master",
  repo_root: get_env("REPO_ROOT") || "workspace",
  git_ssh_key: {:home, ".ssh/id_rsa"},
  git_user_name: get_env("GIT_USER", "plural"),
  git_user_email: get_env("GIT_EMAIL", "console@plural.sh"),
  url: add_https.(get_env("HOST")),
  hostname: get_env("HOST"),
  ext_url: add_https.(get_env("EXT_HOST") || get_env("HOST")),
  webhook_url: add_https.(get_env("WEBHOOK_HOST") || get_env("EXT_HOST") || get_env("HOST")),
  cluster_name: get_env("CLUSTER_NAME"),
  is_demo_project: !!get_env("IS_DEMO_PROJECT"),
  is_sandbox: !!get_env("CONSOLE_SANDBOX"),
  provider: provider,
  sidecar_token: Console.rand_alphanum(32),
  sidecar_token_path: "/shared",
  build_id: get_env("CONSOLE_BUILD_ID"),
  kas_dns: get_env("KAS_DNS"),
  cloud: get_env("CONSOLE_CLOUD") == "true",
  cloud_instance: get_env("CONSOLE_CLOUD_INSTANCE"),
  es_password: get_env("CONSOLE_CLOUD_ES_PASSWORD"),
  vmetrics_tenant: get_env("CONSOLE_VMETRICS_TENANT"),
  vmetrics_url: get_env("CONSOLE_VMETRICS_URL"),
  es_url: get_env("CONSOLE_CLOUD_ES_URL"),
  plural_o11y: get_env("CONSOLE_CLOUD_OBSERVABILITY_PLURAL") == "true",
  telemetry_url: get_env("CONSOLE_CLOUD_TELEMETRY_URL"),
  byok: get_env("CONSOLE_BYOK") == "true",
  cloudquery: get_env("CONSOLE_CLOUDQUERY") == "true",
  airgap: get_env("CONSOLE_AIRGAP") == "true",
  nowatchers: get_env("CONSOLE_NOWATCHERS") == "true",
  workbench_default: get_env("CONSOLE_WORKBENCH_DEFAULT") == "true",
  oidc_name: get_env("CONSOLE_OIDC_LOGIN_NAME"),
  agent_helm_values: (case get_env("CONSOLE_AGENT_HELM_VALUES_PATH") do
    path when is_binary(path) and byte_size(path) > 0 ->
      case File.read(path) do
        {:ok, contents} -> contents
        {:error, _} -> get_env("CONSOLE_AGENT_HELM_VALUES")
      end
    _ ->
      get_env("CONSOLE_AGENT_HELM_VALUES")
  end),
  qove_key: get_env("CONSOLE_QOVE_PUBLIC_KEY"),
  csp_report_only: get_env("CONSOLE_CSP_REPORT_ONLY") == "true",
  access_token_sudo: get_env("CONSOLE_DISABLE_ACCESS_TOKEN_SUDO") != "true",
  cloud_override: get_env("CONSOLE_CLOUD_OVERRIDE")

if git_url && String.starts_with?(git_url, "https") do
  config :console,
    git_ssh_key: :pass
end

if is_set("GITHUB_RAW_URL") do
  config :console,
    github_raw_url: get_env("GITHUB_RAW_URL")
end

if !!get_env("CONSOLE_LOGIN_KEY") and get_env("CONSOLE_LOGIN_EMAIL") do
  config :console, :login_link,
    key: get_env("CONSOLE_LOGIN_KEY"),
    email: get_env("CONSOLE_LOGIN_EMAIL")
end

if is_set("CONSOLE_ADMIN_EMAILS") do
  config :console,
    admin_emails: String.split(get_env("CONSOLE_ADMIN_EMAILS"), ~r/\s*,\s*/, trim: true)
end

if is_set("CONSOLE_GROUPS_WHITELIST") do
  config :console,
    groups_whitelist: String.split(get_env("CONSOLE_GROUPS_WHITELIST"), ~r/\s*,\s*/, trim: true)
end

config :console,
  org_email_suffix: get_env("ORG_EMAIL_SUFFIX", "")

if is_set("CONSOLE_DEPLOY_OPERATOR_URL") do
  config :console,
    deploy_url: get_env("CONSOLE_DEPLOY_OPERATOR_URL")
end

if is_set("CONSOLE_ARTIFACTS_URL") do
  config :console,
    artifacts_url: get_env("CONSOLE_ARTIFACTS_URL")
end

if is_set("CONSOLE_DEFAULT_GIT_PASSWORD") do
  config :console,
    git_auth_attrs: %{
      password: get_env("CONSOLE_DEFAULT_GIT_PASSWORD"),
      username: get_env("CONSOLE_DEFAULT_GIT_USERNAME") || "apikey"
    }
end

if is_set("CONSOLE_DEFAULT_GIT_PRIVATE_KEY") do
  config :console,
    git_auth_attrs: %{
      private_key: get_env("CONSOLE_DEFAULT_GIT_PRIVATE_KEY"),
      passphrase: get_env("CONSOLE_DEFAULT_GIT_PASSPHRASE")
    }
end

if is_set("BACKUP_ACCESS_KEY") and is_set("BACKUP_SECRET_ACCESS_KEY") do
  config :console, :backup_keys,
    s3_access_key_id: get_env("BACKUP_ACCESS_KEY"),
    s3_secret_access_key: get_env("BACKUP_SECRET_ACCESS_KEY")
end

if is_set("CONSOLE_HYDRA_ADMIN") and is_set("CONSOLE_HYDRA_PUBLIC") do
  config :console, Console.Hydra.Client,
    hydra_admin: get_env("CONSOLE_HYDRA_ADMIN"),
    hydra_public: get_env("CONSOLE_HYDRA_PUBLIC")
end

if is_set("CONSOLE_GITHUB_APP_ID") and is_set("CONSOLE_GITHUB_APP_PEM") do
  config :console,
    github_app_id: get_env("CONSOLE_GITHUB_APP_ID"),
    github_app_pem: get_env("CONSOLE_GITHUB_APP_PEM")
end

if is_set("CONSOLE_DEFAULT_PROJECT_NAME") do
  config :console,
    default_project_name: get_env("CONSOLE_DEFAULT_PROJECT_NAME")
end

if is_set("CONSOLE_SERVICE_ACCOUNT_DOMAIN") do
  config :console,
    service_account_domain: get_env("CONSOLE_SERVICE_ACCOUNT_DOMAIN")
end

if is_set("CONSOLE_GITHUB_HTTP_PROXY") do
  config :tentacat,
    request_options: [proxy: to_charlist(get_env("CONSOLE_GITHUB_HTTP_PROXY"))]
end

if is_set("CONSOLE_SENTRY_DSN") do
  config :sentry,
    dsn: get_env("CONSOLE_SENTRY_DSN")
end

if is_set("CONSOLE_REFRESH_TOKEN_EXPIRY") do
  config :console, :refresh_token_expiry, get_env("CONSOLE_REFRESH_TOKEN_EXPIRY")
end

if is_set("CONSOLE_JIT_MAX_DURATION") do
  config :console, :jit_max_duration, get_env("CONSOLE_JIT_MAX_DURATION")
end

if get_env("CONSOLE_OIDC_SYNC") == "full" do
  config :console, :oidc_sync, :full
end

if get_env("CONSOLE_ASSETS_PROXY_URL") do
  config :console, :assets_proxy_url, get_env("CONSOLE_ASSETS_PROXY_URL")
end

if is_set("CONSOLE_AI_DEFAULTS") do
  {:ok, ai_defaults} = JSON.decode(get_env("CONSOLE_AI_DEFAULTS"))
  Enum.each(ai_defaults, fn
    {key, %{} = value} when key in ~w(openai azure vertex anthropic bedrock) ->
      config :console, :ai_defaults, "#{key}": %{
        model: value["model"],
        tool_model: value["tool_model"],
        embedding_model: value["embedding_model"],
        decision_model: value["decision_model"]
      }
    _ -> :ok
  end)
end

# how long a cluster's deploy token keeps working in full after its operator first federates, so runs started by an older
# operator can finish, see Console.Federation.narrow/1
if is_set("FEDERATION_NARROW_GRACE") do
  config :console, :federation_narrow_grace, String.to_integer(get_env("FEDERATION_NARROW_GRACE"))
end

# the user the console controller acts as, its --impersonate-user
if is_set("MGMT_CONTROLLER_USER") do
  config :console, :mgmt_controller_user, get_env("MGMT_CONTROLLER_USER")
end

# the service account the console controller of the management cluster runs as, which authenticates as console@plural.sh
# with its service account token, see Console.Federation.Mgmt
cond do
  is_set("MGMT_CONTROLLER_SUBJECT") ->
    config :console, :mgmt_controller_subject, get_env("MGMT_CONTROLLER_SUBJECT")
  is_set("CONSOLE_CONTROLLER_SERVICE_ACCOUNT") ->
    config :console, :mgmt_controller_subject, "system:serviceaccount:#{get_env("NAMESPACE")}:#{get_env("CONSOLE_CONTROLLER_SERVICE_ACCOUNT")}"
  true -> :ok
end

if is_set("KAS_SERVICE") do
  config :console, :kas_service, get_env("KAS_SERVICE")
else
  config :console, :kas_service, "console-kas-service.#{get_env("NAMESPACE")}:8154"
end

config :console,
  :kas_insecure_skip_tls_verify,
  get_env("KAS_INSECURE_SKIP_TLS_VERIFY") == "true"

object_store_provider = get_env("CONSOLE_OBJECT_STORE_PROVIDER") || ""

# One backend only. An empty provider follows the chart: s3, then azure, then gcs.
cond do
  object_store_provider in ["", "s3"] and is_set("CONSOLE_S3_BUCKET") ->
    s3_region = get_env("CONSOLE_S3_REGION") || "us-east-1"
    s3_endpoint = get_env("CONSOLE_S3_ENDPOINT")

    s3_config =
      if s3_endpoint do
        uri =
          case URI.parse(s3_endpoint) do
            %URI{host: nil} -> URI.parse("https://#{s3_endpoint}")
            uri -> uri
          end

        [
          scheme: "#{uri.scheme || "https"}://",
          host: uri.host,
          port: uri.port || if(uri.scheme == "http", do: 80, else: 443),
          region: s3_region
        ]
      else
        [region: s3_region]
      end

    config :console,
      object_store: true,
      object_store_path: get_env("CONSOLE_OBJECT_STORE_PATH") || "plrl"

    config :ex_aws,
      region: s3_region,
      s3: s3_config

    config :waffle,
      storage: Waffle.Storage.S3,
      bucket: get_env("CONSOLE_S3_BUCKET"),
      asset_host: get_env("CONSOLE_S3_ENDPOINT"),
      region: s3_region,
      virtual_host: is_nil(s3_endpoint)

  object_store_provider in ["", "azure"] and is_set("CONSOLE_AZURE_STORAGE_ACCOUNT") ->
    config :console,
      object_store: true,
      object_store_path: get_env("CONSOLE_OBJECT_STORE_PATH") || "plrl"

    # without an access key, auth comes from workload identity
    config :waffle,
      storage: (if is_set("CONSOLE_AZURE_STORAGE_ACCESS_KEY"), do: Waffle.Storage.Azure, else: Console.Storage.Azure),
      storage_account: get_env("CONSOLE_AZURE_STORAGE_ACCOUNT"),
      container: get_env("CONSOLE_AZURE_STORAGE_CONTAINER"),
      access_key: get_env("CONSOLE_AZURE_STORAGE_ACCESS_KEY")

  object_store_provider in ["", "gcs"] and is_set("CONSOLE_GCS_BUCKET") ->
    config :console,
      object_store: true,
      object_store_path: get_env("CONSOLE_OBJECT_STORE_PATH") || "plrl"

    config :waffle,
      storage: Console.Storage.GCS,
      bucket: get_env("CONSOLE_GCS_BUCKET")

  true ->
    :ok
end

if is_set("CONSOLE_PSEUDOFS_ADDR") do
  config :console, pseudofs: get_env("CONSOLE_PSEUDOFS_ADDR")
end

config :console,
  kas_devbox_grpc_addr: get_env("KAS_DEVBOX_GRPC_ADDR"),
  kas_devbox_secret: get_env("KAS_DEVBOX_SECRET"),
  kas_devbox_stream_url: get_env("KAS_DEVBOX_STREAM_URL"),
  devbox_stream_token_key: get_env("DEVBOX_STREAM_TOKEN_KEY") || get_env("KAS_DEVBOX_SECRET")

if is_set("CONSOLE_INSTANCE_DETAILS") do
  case JSON.decode(get_env("CONSOLE_INSTANCE_DETAILS")) do
    {:ok, %{} = details} -> config :console, :details, details
    _ -> :ok
  end
end
