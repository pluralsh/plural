defmodule ConsoleWeb.OpenAPI.SCM.ConnectionController do
  use ConsoleWeb, :api_controller
  alias Console.Deployments.Git
  alias Console.Schema.ScmConnection

  plug Scope, [resource: :self_service, action: :read] when action in [:show]
  plug Scope, [resource: :self_service, action: :read] when action in [:index]
  plug Scope, [resource: :catalog, action: :write] when action in [:create, :update, :delete]

  operation :show,
    operation_id: "GetScmConnection",
    tags: ["scm"],
    "x-required-scopes": ["self_service.read"],
    parameters: [
      id: [in: :path, schema: %{type: :string}, required: true]
    ],
    responses: [ok: OpenAPI.SCM.Connection]
  def show(conn, %{"id" => id}) do
    Git.get_scm_connection!(id)
    |> in_scope(conn)
    |> successful(conn, OpenAPI.SCM.Connection)
  end

  operation :index,
    operation_id: "ListScmConnections",
    tags: ["scm"],
    "x-required-scopes": ["self_service.read"],
    parameters: [
      page: [in: :query, schema: %{type: :integer}, required: false],
      per_page: [in: :query, schema: %{type: :integer}, required: false]
    ],
    responses: [ok: OpenAPI.SCM.Connection.List]
  def index(conn, _params) do
    ScmConnection.ordered()
    |> in_scope(conn)
    |> paginate(conn, OpenAPI.SCM.Connection)
  end

  operation :create,
    operation_id: "CreateScmConnection",
    tags: ["scm"],
    "x-required-scopes": ["catalog.write"],
    request_body: OpenAPI.SCM.ConnectionInput,
    responses: [ok: OpenAPI.SCM.Connection]
  def create(conn, _) do
    user = Console.Guardian.Plug.current_resource(conn)
    to_attrs(conn.private.oaskit.body_params)
    |> Git.create_scm_connection(user)
    |> successful(conn, OpenAPI.SCM.Connection)
  end

  operation :update,
    operation_id: "UpdateScmConnection",
    tags: ["scm"],
    "x-required-scopes": ["catalog.write"],
    parameters: [
      id: [in: :path, schema: %{type: :string}, required: true]
    ],
    request_body: OpenAPI.SCM.ConnectionInput,
    responses: [ok: OpenAPI.SCM.Connection]
  def update(conn, %{"id" => id}) do
    user = Console.Guardian.Plug.current_resource(conn)

    to_attrs(conn.private.oaskit.body_params)
    |> Git.update_scm_connection(id, user)
    |> successful(conn, OpenAPI.SCM.Connection)
  end

  operation :delete,
    operation_id: "DeleteScmConnection",
    tags: ["scm"],
    "x-required-scopes": ["catalog.write"],
    parameters: [
      id: [in: :path, schema: %{type: :string}, required: true]
    ],
    responses: [ok: OpenAPI.SCM.Connection]
  def delete(conn, %{"id" => id}) do
    user = Console.Guardian.Plug.current_resource(conn)

    Git.delete_scm_connection(id, user)
    |> successful(conn, OpenAPI.SCM.Connection)
  end
end
