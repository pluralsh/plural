defmodule ConsoleWeb.OpenAPI.AI.SentinelController do
  @moduledoc """
  OpenAPI controller for managing sentinels.

  A sentinel is an automated monitoring and testing system that runs checks against
  your infrastructure. Sentinels can perform log analysis, Kubernetes resource checks,
  and integration tests across clusters.
  """
  use ConsoleWeb, :api_controller
  import Console.Deployments.Policies, only: [allow: 3]
  alias Console.Deployments.Sentinels
  alias Console.Schema.Sentinel

  plug Scope, [resource: :sentinel, action: :read] when action in [:show, :show_by_name, :index, :trigger]

  @doc """
  Fetches a sentinel by id.
  """
  operation :show,
    operation_id: "GetSentinel",
    tags: ["sentinel"],
    "x-required-scopes": ["sentinel.read"],
    parameters: [
      id: [in: :path, schema: %{type: :string}, required: true, description: "The unique identifier of the sentinel"]
    ],
    responses: [ok: OpenAPI.AI.Sentinel]
  def show(conn, %{"id" => id}) do
    user = Console.Guardian.Plug.current_resource(conn)
    Sentinels.get_sentinel!(id)
    |> allow(user, :read)
    |> successful(conn, OpenAPI.AI.Sentinel)
  end

  @doc """
  Fetches a sentinel by name.
  """
  operation :show_by_name,
    operation_id: "GetSentinelByName",
    tags: ["sentinel"],
    "x-required-scopes": ["sentinel.read"],
    parameters: [
      name: [in: :query, schema: %{type: :string}, required: true, description: "The exact name of the sentinel"]
    ],
    responses: [ok: OpenAPI.AI.Sentinel]
  def show_by_name(conn, %{"name" => name}) do
    user = Console.Guardian.Plug.current_resource(conn)
    Sentinels.get_sentinel_by_name!(name)
    |> allow(user, :read)
    |> successful(conn, OpenAPI.AI.Sentinel)
  end

  @doc """
  Lists sentinels with optional filtering by status and search query.
  """
  operation :index,
    operation_id: "ListSentinels",
    tags: ["sentinel"],
    "x-required-scopes": ["sentinel.read"],
    parameters: [
      status: [in: :query, schema: %{type: :string, enum: [:pending, :success, :failed]}, required: false, description: "Filter by sentinel status"],
      q: [in: :query, schema: %{type: :string}, required: false, description: "Search sentinels by name"],
      page: [in: :query, schema: %{type: :integer}, required: false, description: "Page number for pagination"],
      per_page: [in: :query, schema: %{type: :integer}, required: false, description: "Number of items per page"]
    ],
    responses: [ok: OpenAPI.AI.Sentinel.List]
  def index(conn, _params) do
    user = Console.Guardian.Plug.current_resource(conn)
    query_params = conn.private.oaskit.query_params

    Sentinel.ordered()
    |> Sentinel.for_user(user)
    |> apply_filters(query_params)
    |> in_scope(conn)
    |> paginate(conn, OpenAPI.AI.Sentinel)
  end

  defp apply_filters(query, params) do
    Enum.reduce(params, query, fn
      {:status, status}, q when is_binary(status) ->
        Sentinel.for_status(q, status)
      {:q, search}, q when is_binary(search) and byte_size(search) > 0 ->
        Sentinel.search(q, search)
      _, q -> q
    end)
  end

  @doc """
  Triggers a sentinel run.

  This creates a new sentinel run that will execute all configured checks.
  The run starts in a pending state and executes asynchronously.
  """
  operation :trigger,
    operation_id: "TriggerSentinel",
    tags: ["sentinel"],
    "x-required-scopes": ["sentinel.read"],
    parameters: [
      id: [in: :path, schema: %{type: :string}, required: true, description: "The sentinel ID or name:<name> reference to trigger"]
    ],
    request_body: OpenAPI.AI.SentinelRunOverridesInput,
    responses: [ok: OpenAPI.AI.SentinelRun]
  def trigger(conn, %{"id" => id}) do
    user = Console.Guardian.Plug.current_resource(conn)

    conn.private.oaskit.body_params
    |> to_attrs()
    |> Sentinels.run_sentinel(resolve_sentinel(id), user)
    |> when_ok(&Repo.preload(&1, [:jobs]))
    |> successful(conn, OpenAPI.AI.SentinelRun)
  end

  defp resolve_sentinel("name:" <> name), do: Sentinels.get_sentinel_by_name!(name)
  defp resolve_sentinel(id), do: Sentinels.get_sentinel!(id)
end
