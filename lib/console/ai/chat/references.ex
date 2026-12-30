defmodule Console.AI.Chat.References do
  @moduledoc """
  Authorizes the records a chat thread, its session or a pin points at.  Their contents end up in the thread's prompts
  and are readable through it, so a user has to be able to read them in their own right.
  """
  alias Console.AI.{Policy, Research}
  alias Console.Deployments.Policies
  alias Console.Repo
  alias Console.Schema.{AiInsight, AgentRuntime, ChatThread, CloudConnection, Cluster, Flow, InfraResearch, Service, User}

  @references [
    insight_id: AiInsight,
    thread_id: ChatThread,
    flow_id: Flow,
    service_id: Service,
    research_id: InfraResearch,
    connection_id: CloudConnection,
    cluster_id: Cluster,
    runtime_id: AgentRuntime
  ]

  @doc """
  Only checks the references being changed, so losing access to one doesn't prevent other updates.  One that doesn't
  exist is left to its foreign key constraint.
  """
  @spec allow(Ecto.Changeset.t, User.t) :: {:ok, Ecto.Changeset.t} | Console.error
  def allow(%Ecto.Changeset{changes: changes} = cs, %User{} = user) do
    with :ok <- check(changes, user),
         :ok <- check_session(changes, user),
      do: {:ok, cs}
  end

  defp check_session(%{session: %Ecto.Changeset{changes: changes}}, user), do: check(changes, user)
  defp check_session(_, _), do: :ok

  defp check(changes, user) do
    Enum.reduce_while(@references, :ok, fn {field, schema}, _ ->
      case reference(schema, changes[field], user) do
        {:error, _} = err -> {:halt, err}
        _ -> {:cont, :ok}
      end
    end)
  end

  defp reference(schema, id, user) when is_binary(id) do
    with %{} = resource <- Repo.get(schema, id),
      do: can?(user, resource)
  end
  defp reference(_, _, _), do: :ok

  defp can?(user, %AiInsight{} = insight), do: Policy.can?(user, insight, :read)
  defp can?(user, %ChatThread{} = thread), do: Policy.can?(user, thread, :read)
  defp can?(user, %InfraResearch{} = research), do: Research.authorized(research, user)
  # clusters are listed for whoever can read just some of their services
  defp can?(user, %Cluster{} = cluster), do: Policies.can?(user, cluster, :view)
  # and runtimes for whoever can create runs on them
  defp can?(user, %AgentRuntime{} = runtime) do
    with {:error, _} <- Policies.can?(user, runtime, :create),
      do: Policies.can?(user, runtime, :read)
  end
  defp can?(user, resource), do: Policies.can?(user, resource, :read)
end
