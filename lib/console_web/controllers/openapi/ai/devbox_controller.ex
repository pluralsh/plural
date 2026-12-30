defmodule ConsoleWeb.OpenAPI.AI.DevboxController do
  @moduledoc """
  OpenAPI controller for devboxes, the sandbox templates workbenches start instances of.
  """
  use ConsoleWeb, :api_controller
  import Console.Deployments.Policies, only: [allow: 3]
  alias Console.Devboxes
  alias Console.Schema.Devbox

  plug Scope, [resource: :workbench, action: :read] when action in [:show, :index]

  @doc """
  Fetches a devbox by id.
  """
  operation :show,
    operation_id: "GetDevbox",
    tags: ["devbox"],
    "x-required-scopes": ["workbench.read"],
    parameters: [
      id: [in: :path, schema: %{type: :string}, required: true, description: "The unique identifier of the devbox"]
    ],
    responses: [ok: OpenAPI.AI.Devbox]
  def show(conn, %{"id" => id}) do
    user = Console.Guardian.Plug.current_resource(conn)

    Devboxes.fetch_devbox(id, user)
    |> successful(conn, OpenAPI.AI.Devbox)
  end

  @doc """
  Lists devboxes, optionally only those on a cluster or attached to a workbench.
  """
  operation :index,
    operation_id: "ListDevboxes",
    tags: ["devbox"],
    "x-required-scopes": ["workbench.read"],
    parameters: [
      q: [in: :query, schema: %{type: :string}, required: false, description: "Search devboxes by name"],
      cluster_id: [in: :query, schema: %{type: :string}, required: false, description: "Only devboxes on this cluster"],
      workbench_id: [in: :query, schema: %{type: :string}, required: false, description: "Only devboxes attached to this workbench"],
      page: [in: :query, schema: %{type: :integer}, required: false, description: "Page number for pagination"],
      per_page: [in: :query, schema: %{type: :integer}, required: false, description: "Number of items per page"]
    ],
    responses: [ok: OpenAPI.AI.Devbox.List]
  def index(conn, _params) do
    user = Console.Guardian.Plug.current_resource(conn)

    with {:ok, _} <- allow(%Devbox{}, user, :read) do
      Devbox.ordered()
      |> apply_filters(conn.private.oaskit.query_params)
      |> in_scope(conn)
      |> paginate(conn, OpenAPI.AI.Devbox)
    end
  end

  defp apply_filters(query, params) do
    Enum.reduce(params, query, fn
      {:q, q}, query when is_binary(q) and byte_size(q) > 0 -> Devbox.search(query, q)
      {:cluster_id, id}, query when is_binary(id) -> Devbox.for_cluster(query, id)
      {:workbench_id, id}, query when is_binary(id) -> Devbox.for_workbench(query, id)
      _, query -> query
    end)
  end
end
