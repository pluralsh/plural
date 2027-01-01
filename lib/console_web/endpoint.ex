defmodule ConsoleWeb.Endpoint do
  use Sentry.PlugCapture
  use Phoenix.Endpoint, otp_app: :console
  use Absinthe.Phoenix.Endpoint

  def run_docset(pubsub, docs_and_topics, mutation_result),
    do: ConsoleWeb.Subscriptions.run_docset(pubsub, docs_and_topics, mutation_result)

  # x_headers: egress tags a devbox's requests with its instance (see ConsoleWeb.Plugs.DevboxSignIn)
  socket "/socket/gql-ws", ConsoleWeb.GraphqlWSSocket,
    websocket: [path: "", subprotocols: ["graphql-transport-ws"], check_origin: false, connect_info: [:x_headers]]

  socket "/socket", ConsoleWeb.UserSocket,
    websocket: [check_origin: false, connect_info: [:x_headers]],
    longpoll: false

  socket "/ext/socket", ConsoleWeb.ExternalSocket,
    websocket: [check_origin: false],
    longpoll: false

  socket "/ext/socket/gql-ws", ConsoleWeb.ExternalGraphqlWSSocket,
    websocket: [path: "", subprotocols: ["graphql-transport-ws"], check_origin: false]

  # Serve at "/" the static files from "priv/static" directory.
  #
  # You should set gzip to true if you are running phx.digest
  # when deploying your static files in production.
  @static Plug.Static.init(
    at: "/",
    from: :console,
    headers: %{"x-content-type-options" => "nosniff"}
  )

  plug :static

  # Code reloading can be explicitly enabled under the
  # :code_reloader configuration of your endpoint.
  if code_reloading? do
    socket "/phoenix/live_reload/socket", Phoenix.LiveReloader.Socket
    plug Phoenix.LiveReloader
    plug Phoenix.CodeReloader
  end

  plug Plug.RequestId
  plug Plug.Telemetry, event_prefix: [:phoenix, :endpoint]

  plug CORSPlug
  plug ConsoleWeb.Plugs.RemoteIp
  plug ConsoleWeb.Plugs.AuditContext
  plug ConsoleWeb.Plugs.SecureHeaders
  plug ConsoleWeb.Plugs.RetryAfter

  plug ConsoleWeb.ProxyRouter

  plug ConsoleWeb.Plugs.Parsers, skip: [
    ~w(ext v1 webhooks),
    ~w(ext v1 states terraform),
    ~w(ext v1 ai openai)
  ]

  plug Sentry.PlugContext, body_scrubber: {ConsoleWeb.Sentry, :scrub_params}

  plug Plug.MethodOverride
  plug Plug.Head

  # plug ConsoleWeb.Plugs.MetricsExporter

  # The session will be stored in the cookie and signed,
  # this means its contents can be read but not tampered with.
  # Set :encryption_salt if you would also like to encrypt it.
  plug Plug.Session,
    store: :cookie,
    key: "_watchman_key",
    signing_salt: "cyhBqo3d"

  plug Hammer.Plug, [
    rate_limit: &Console.rate_limit/0,
    by: :ip
  ]

  plug ConsoleWeb.Router

  # the console's page is left to `ConsoleWeb.PageController`, which adds its content security policy
  defp static(%Plug.Conn{path_info: [file]} = conn, _) do
    case URI.decode(file) do
      "index.html" -> conn
      _ -> Plug.Static.call(conn, @static)
    end
  end
  defp static(conn, _), do: Plug.Static.call(conn, @static)
end
