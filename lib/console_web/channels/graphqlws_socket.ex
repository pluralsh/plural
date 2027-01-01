defmodule ConsoleWeb.GraphqlWSSocket do
  use Absinthe.GraphqlWS.Socket,
    schema: Console.GraphQl,
    pipeline: {Console.GraphQl.Limits, :pipeline}
  alias Console.Schema.User
  alias Console.Services.Users

  # 5s graphql-ws text-frame ping interval (see comment on ExternalGraphqlWSSocket below)
  @gql_ping_interval 5_000

  @impl Absinthe.GraphqlWS.Socket
  def handle_init(params, socket) do
    with {:ok, token} <- fetch_token(params),
         {:ok, current_user, claims} <- resolve_user(token),
         # a sign-in arriving from a devbox is held to its owner and its runner's setting
         from = sign_in_instance(socket),
         true <- Console.Devboxes.console_sign_in_allowed?(from, current_user) do
      # closes when the owner blocks sign-ins from that devbox or it ends
      if from, do: Phoenix.PubSub.subscribe(Console.PubSub, Console.Devboxes.sign_in_topic(from))
      :timer.send_interval(@gql_ping_interval, :gql_ws_keepalive)
      # subscriptions authorize every delivery against this user, so its groups must be loaded up front
      current_user = Console.Services.Rbac.preload(current_user)
      {:ok, %{name: current_user.email}, assign_context(socket, current_user: current_user, session_sudo: Console.Sudo.session_required?(claims))}
    else
      _ -> {:error, %{}, socket}
    end
  end

  # graphql-ws text-frame ping - see ExternalGraphqlWSSocket below for rationale
  @impl Absinthe.GraphqlWS.Socket
  def handle_message(%Phoenix.Socket.Broadcast{event: "disconnect"}, socket), do: {:stop, :normal, socket}
  def handle_message(:gql_ws_keepalive, socket),
    do: {:push, {:text, ~s({"type":"ping"})}, socket}
  def handle_message(_message, socket), do: {:ok, socket}

  defp sign_in_instance(%{connect_info: %{x_headers: x}}), do: Console.Devboxes.sign_in_instance(x)
  defp sign_in_instance(_), do: nil

  def fetch_token(%{"Authorization" => "Bearer " <> token}), do: {:ok, token}
  def fetch_token(%{"Authorization" => "Token " <> token}), do: {:ok, token}
  def fetch_token(%{"token" => "Bearer " <> token}), do: {:ok, token}
  def fetch_token(%{"token" => "Token " <> token}), do: {:ok, token}
  def fetch_token(%{"token" => token}), do: {:ok, token}
  def fetch_token(_), do: {:error, :notoken}

  defp resolve_user("console-" <> _ = token) do
    case Users.get_by_token(token) do
      %User{} = user -> {:ok, user, nil}
      _ -> {:error, :unauthorized}
    end
  end

  defp resolve_user(token) do
    case Console.Guardian.resource_from_token(token) do
      {:ok, %User{} = user, claims} -> {:ok, user, claims}
      _ -> {:error, :unauthorized}
    end
  end
end

defmodule ConsoleWeb.ExternalGraphqlWSSocket do
  use Absinthe.GraphqlWS.Socket,
    schema: Console.ExternalGraphQl,
    # scoped workloads may only run the subscriptions their clients build, see Console.Federation.Documents
    pipeline: {Console.Federation.Documents.Phase, :pipeline}
  alias Console.Schema.Cluster
  alias Console.Federation

  # 5s graphql-ws text-frame ping interval.
  #
  # The library's built-in keepalive sends RFC 6455 control-frame pings (opcode 0x09).
  # Nginx and cloud load-balancers treat WS control frames as protocol overhead and do
  # NOT count them toward their idle-timeout counters — only TEXT/BINARY data frames do.
  # This causes the proxy to close idle connections after its configured timeout (default
  # 60 s for nginx), producing the observed ~61 s reconnect cycle even though the library
  # keepalive is active.
  #
  # graphql-ws {"type":"ping"} messages are TEXT frames. go-graphql-client handles them
  # via GQLPing and responds with {"type":"pong"} (also a TEXT frame), so real data flows
  # in both directions every 5 s and the proxy idle timer never fires.
  @gql_ping_interval 5_000
  @workload_check_interval 30_000

  @impl Absinthe.GraphqlWS.Socket
  def handle_init(params, socket) do
    with {:ok, token} <- fetch_token(params),
         %Cluster{} = cluster <- Federation.authenticate(token) do
      :timer.send_interval(@gql_ping_interval, :gql_ws_keepalive)
      watch_workload(cluster, token)
      {:ok, %{name: cluster.handle}, socket |> Absinthe.GraphqlWS.Util.assign(:token, token) |> assign_context(cluster: cluster)}
    else
      _ -> {:error, %{}, socket}
    end
  end

  @impl Absinthe.GraphqlWS.Socket
  def handle_message(:gql_ws_keepalive, socket),
    do: {:push, {:text, ~s({"type":"ping"})}, socket}
  # a scoped workload's socket only lives as long as its token, and the run it is bound to
  def handle_message(:workload_expired, socket), do: {:stop, :normal, socket}
  def handle_message(:workload_check, %{assigns: %{token: token}} = socket) do
    case Federation.authenticate(token) do
      %Cluster{} -> {:ok, socket}
      _ -> {:stop, :normal, socket}
    end
  end
  # the operator's lives as long as its cluster is federated, however many of its short lived tokens that takes
  def handle_message({:operator_check, cluster_id}, socket) do
    case Federation.federated?(cluster_id) do
      true -> {:ok, socket}
      false -> {:stop, :normal, socket}
    end
  end
  def handle_message(_message, socket), do: {:ok, socket}

  @doc """
  How long a connection lasts, by what authenticated it.

    * `:token` - a scoped workload (a stack run, an agent run...) is let in for as long as its token and the run it is bound to
    * `:federation` - the deployment operator authenticates once, with a token which lasts minutes, and then holds this
      connection for as long as its cluster stays federated.  Ending it with the token would end it every few minutes, and
      the operator only opens another when it next polls, which is time it is told of nothing, such as new stack runs
    * `:none` - a deploy token, which doesn't expire
  """
  @spec lifetime(Cluster.t) :: :token | :federation | :none
  def lifetime(%Cluster{scopes: [_ | _], workload: %{exp: exp}}) when is_integer(exp), do: :token
  def lifetime(%Cluster{scopes: nil, workload: %{kind: "operator"}}), do: :federation
  def lifetime(_), do: :none

  defp watch_workload(%Cluster{} = cluster, _) do
    case lifetime(cluster) do
      :token ->
        :timer.send_interval(@workload_check_interval, :workload_check)
        Process.send_after(self(), :workload_expired, max(cluster.workload.exp * 1000 - System.system_time(:millisecond), 0))
      :federation -> :timer.send_interval(@workload_check_interval, {:operator_check, cluster.id})
      :none -> :ok
    end
  end

  def fetch_token(%{"Authorization" => "Bearer " <> token}), do: {:ok, token}
  def fetch_token(%{"token" => "Bearer " <> token}), do: {:ok, token}
  def fetch_token(%{"token" => token}), do: {:ok, token}
  def fetch_token(_), do: {:error, :notoken}
end
