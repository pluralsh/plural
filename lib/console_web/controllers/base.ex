defmodule ConsoleWeb.Controllers.Base do
  alias Phoenix.Controller
  alias Console.Schema.{AccessToken, User}
  alias Console.Users.AccessTokens

  def to_attrs(struct) do
    Console.mapify(struct)
    |> Enum.reject(fn {_, v} -> is_nil(v) end)
    |> Map.new()
  end

  def successful(%{__struct__: _} = struct, conn, schema),
    do: Controller.json(conn, schema.wire_format(struct))
  def successful({:ok, result}, conn, schema),
    do: Controller.json(conn, schema.wire_format(result))
  def successful(pass, _, _), do: pass

  @doc """
  Holds a resource, or the results of a query, to the ids the caller's token is limited to.  For actions that don't go
  through `Console.Deployments.Policies`, which does the same for a single resource.
  """
  def in_scope(%{__meta__: _, id: id} = resource, conn) do
    case Console.Guardian.Plug.current_resource(conn) do
      %User{scopes: [_ | _] = scopes, api: api} ->
        case AccessTokens.scopes_match?(scopes, api, id) do
          true -> {:ok, resource}
          false -> {:error, "token scopes not satisfied"}
        end
      _ -> {:ok, resource}
    end
  end
  def in_scope(query, conn) do
    case Console.Guardian.Plug.current_resource(conn) do
      %User{scopes: [_ | _] = scopes, api: api} ->
        AccessToken.for_scoped_ids(query, AccessTokens.scoped_ids(scopes, api))
      _ -> query
    end
  end

  def paginate(query, conn, schema, mapper \\ & &1) do
    Console.Repo.paginate(query, pagination(conn))
    |> Enum.map(mapper)
    |> then(&Controller.json(conn, schema.wire_format(&1)))
  end

  @doc """
  Drops a resource's helm values unless the user passes `action` on it, as graphql does for `helm.values`, see
  `Console.GraphQl.Resolvers.Deployments.helm_values/3`
  """
  def hide_helm_values(%{helm: %Console.Schema.Service.Helm{} = helm} = resource, user, action) do
    case Console.Deployments.Policies.allow(resource, user, action) do
      {:ok, _} -> resource
      _ -> %{resource | helm: Console.Schema.Service.Helm.put_values(helm, nil)}
    end
  end
  def hide_helm_values(resource, _, _), do: resource

  def pagination(conn) do
    case conn.private.oaskit.query_params do
      %{page: p, per_page: pp} -> [limit: pp, offset: (p - 1) * pp]
      _ -> []
    end
  end
end
