defmodule ConsoleWeb.Plugs.Scope do
  @moduledoc """
  Records the scopes an action needs for `Console.Deployments.Policies` to check, and refuses tokens with none of them,
  since plenty of reads never consult a policy.  Those also have to narrow what they return to the ids a token is
  limited to, see `ConsoleWeb.Controllers.Base.in_scope/2`
  """
  alias Console.Schema.{User, Cluster}
  alias Console.Users.AccessTokens
  alias ConsoleWeb.Plugs.Token

  def init(opts), do: opts

  def call(conn, opts) do
    case Console.Guardian.Plug.current_resource(conn) do
      %User{scopes: [_ | _] = token_scopes} = current_user ->
        api      = Keyword.get(opts, :api)
        resource = Keyword.get(opts, :resource)
        action   = Keyword.get(opts, :action)

        apis = generate_scopes(resource, action) |> add_scopes(api)
        case AccessTokens.scopes_match?(token_scopes, apis, nil) do
          true -> Console.Guardian.Plug.put_current_resource(conn, %{current_user | api: apis})
          false ->
            ConsoleWeb.FallbackController.call(conn, {:error, "token scopes not satisfied"})
            |> Plug.Conn.halt()
        end
      _ -> scope_cluster(conn, opts)
    end
  end

  # a scoped workload authenticates as its cluster, see `Console.Federation.Workload`
  defp scope_cluster(conn, opts) do
    case Token.get_cluster(conn) do
      %Cluster{scopes: [_ | _]} = cluster ->
        scopes = generate_scopes(Keyword.get(opts, :resource), Keyword.get(opts, :action))
        Token.put_cluster(conn, %{cluster | api: add_scopes(scopes, Keyword.get(opts, :api))})
      _ -> conn
    end
  end

  defp generate_scopes(resource, :write), do: ~w(#{resource}.write)
  defp generate_scopes(resource, :read), do: ~w(#{resource}.read #{resource}.write)
  defp generate_scopes(resource, scope) when not is_nil(scope), do: ~w(#{resource}.#{scope})
  defp generate_scopes(_, _), do: []

  defp add_scopes(scopes, api) when is_binary(api), do: [api | scopes]
  defp add_scopes(scopes, apis) when is_list(apis), do: apis ++ scopes
  defp add_scopes(scopes, _), do: scopes
end
