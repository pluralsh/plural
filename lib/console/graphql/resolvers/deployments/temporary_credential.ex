defmodule Console.GraphQl.Resolvers.Deployments.TemporaryCredential do
  use Console.GraphQl.Resolvers.Deployments.Base
  alias Console.Deployments.TemporaryCredentials
  alias Console.Deployments.Clusters
  alias Console.Schema.{Cluster, TemporaryCredential, TemporaryCredentialRequest}

  def list_temporary_credentials(args, %{context: %{current_user: user}}) do
    user = Console.Services.Rbac.preload(user)
    with {:ok, query} <- visible_credentials(args, user) |> maybe_cluster(args, user) do
      query
      |> maybe_search(TemporaryCredential, args)
      |> TemporaryCredential.ordered()
      |> paginate(args)
    end
  end

  def resolve_temporary_credential(%{id: id}, %{context: %{current_user: user}}) when is_binary(id) do
    TemporaryCredentials.get_credential!(id)
    |> allow(user, :read)
  end
  def resolve_temporary_credential(%{name: name}, %{context: %{current_user: user}}) when is_binary(name) do
    case TemporaryCredentials.get_credential_by_name(name) do
      %TemporaryCredential{} = cred -> allow(cred, user, :read)
      nil -> {:error, "not found"}
    end
  end
  def resolve_temporary_credential(_, _), do: {:error, "must specify either id or name"}

  def resolve_temporary_credential_request(%{id: id}, %{context: %{current_user: user}}) when is_binary(id) do
    TemporaryCredentials.get_request!(id)
    |> TemporaryCredentials.visible(user)
  end
  def resolve_temporary_credential_request(%{external_id: id}, %{context: %{current_user: user}}) when is_binary(id) do
    case TemporaryCredentials.get_request_by_external_id(id) do
      %TemporaryCredentialRequest{} = req -> TemporaryCredentials.visible(req, user)
      nil -> {:error, "not found"}
    end
  end
  def resolve_temporary_credential_request(_, _), do: {:error, "must specify either id or externalId"}

  def list_temporary_credential_requests(%{approvable: true} = args, %{context: %{current_user: user}}) do
    creds = TemporaryCredential.approvable(Console.Services.Rbac.preload(user))
            |> TemporaryCredential.selected_ids()
    TemporaryCredentialRequest.for_credentials(creds)
    |> request_filters(args)
    |> TemporaryCredentialRequest.ordered()
    |> paginate(args)
  end
  def list_temporary_credential_requests(args, %{context: %{current_user: user}}) do
    TemporaryCredentialRequest.for_user(user.id)
    |> request_filters(args)
    |> TemporaryCredentialRequest.ordered()
    |> paginate(args)
  end

  def temporary_credential_allowed(cred, user, action) do
    case allow(cred, user, action) do
      {:ok, _} -> {:ok, true}
      _ -> {:ok, false}
    end
  end

  def upsert_temporary_credential(%{attributes: attrs}, %{context: %{current_user: user}}),
    do: TemporaryCredentials.upsert_credential(attrs, user)

  def delete_temporary_credential(%{id: id}, %{context: %{current_user: user}}),
    do: TemporaryCredentials.delete_credential(id, user)

  def create_temporary_credential_request(%{attributes: attrs}, %{context: %{current_user: user}}),
    do: TemporaryCredentials.create_request(attrs, user)

  def approve_temporary_credential_request(%{id: id}, %{context: %{current_user: user}}),
    do: TemporaryCredentials.approve_request(id, user)

  def deny_temporary_credential_request(%{id: id}, %{context: %{current_user: user}}),
    do: TemporaryCredentials.deny_request(id, user)

  def cancel_temporary_credential_request(%{id: id}, %{context: %{current_user: user}}),
    do: TemporaryCredentials.cancel_request(id, user)

  def fetch_temporary_credential(%{id: id}, %{context: %{current_user: user} = ctx}),
    do: TemporaryCredentials.fetch_token(id, user, sudo: ctx[:sudo] == true)

  # what you can request is a subset of what you can see
  defp visible_credentials(%{requestable: true}, user), do: TemporaryCredential.requestable(user)
  defp visible_credentials(_, user), do: TemporaryCredential.for_user(user)

  # nothing applies to a cluster you can't read, rather than an error, so the dashboard can just ask
  defp maybe_cluster(query, %{cluster_id: id}, user) when is_binary(id) do
    with %Cluster{} = cluster <- Clusters.get_cluster(id),
         {:ok, cluster} <- allow(cluster, user, :read) do
      {:ok, TemporaryCredential.for_cluster(query, Console.Repo.preload(cluster, [:tags]))}
    else
      _ -> {:ok, TemporaryCredential.none(query)}
    end
  end
  defp maybe_cluster(query, _, _), do: {:ok, query}

  defp request_filters(query, args) do
    Enum.reduce(args, query, fn
      {:credential_id, id}, q when is_binary(id) -> TemporaryCredentialRequest.for_credential(q, id)
      {:cluster_id, id}, q when is_binary(id) -> TemporaryCredentialRequest.for_cluster(q, id)
      {:status, s}, q when not is_nil(s) -> TemporaryCredentialRequest.for_status(q, s)
      {:live, true}, q -> TemporaryCredentialRequest.live(q)
      _, q -> q
    end)
  end
end
