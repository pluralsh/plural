defmodule Console.AI.Policy do
  use Piazza.Policy
  alias Console.Repo
  alias Console.Deployments.Policies, as: Deployments
  alias Console.Schema.{
    User,
    AiInsight,
    Chat,
    ChatThread,
    Stack,
    StackRun,
    Service,
    ServiceComponent,
    Cluster,
    AiPin,
    Alert,
    Flow,
    StackState,
    ClusterInsightComponent
  }

  @insight_preloads [
    :stack, :stack_run, :service, :cluster,
    stack_state: :stack,
    service_component: :service,
    cluster_insight_component: :cluster,
    alert: [:service, :cluster, :flow, :project, :workbench]
  ]

  def can?(%User{id: id}, %AiPin{user_id: id}, _), do: :pass

  def can?(%User{id: id}, %Chat{user_id: id}, _), do: :pass

  def can?(%User{id: id} = user, %ChatThread{user_id: id} = thread, :create) do
    case Repo.preload(thread, [:flow]) do
      %ChatThread{flow: %Flow{} = flow} -> Deployments.can?(user, flow, :read)
      _ -> :pass
    end
  end
  def can?(%User{id: id}, %ChatThread{user_id: id}, _), do: :pass

  def can?(%User{} = u, %Service{} = svc, action), do: Deployments.can?(u, svc, action)
  def can?(%User{} = u, %Stack{} = stack, action), do: Deployments.can?(u, stack, action)

  def can?(user, %AiInsight{} = insight, action) do
    Repo.preload(insight, @insight_preloads)
    |> insight_owner()
    |> case do
      nil -> {:error, "forbidden"}
      owner -> Deployments.can?(user, owner, action)
    end
  end

  def can?(user, %Ecto.Changeset{} = cs, action),
    do: can?(user, apply_changes(cs), action)

  def can?(_, _, _), do: {:error, :forbidden}

  # an insight is as visible as whatever it was generated for
  defp insight_owner(%AiInsight{alert: %Alert{} = alert}),
    do: alert.service || alert.cluster || alert.flow || alert.workbench || alert.project
  defp insight_owner(%AiInsight{stack: %Stack{} = stack}), do: stack
  defp insight_owner(%AiInsight{stack_run: %StackRun{} = run}), do: run
  defp insight_owner(%AiInsight{stack_state: %StackState{stack: stack}}), do: stack
  defp insight_owner(%AiInsight{service: %Service{} = svc}), do: svc
  defp insight_owner(%AiInsight{service_component: %ServiceComponent{service: svc}}), do: svc
  defp insight_owner(%AiInsight{cluster: %Cluster{} = cluster}), do: cluster
  defp insight_owner(%AiInsight{cluster_insight_component: %ClusterInsightComponent{cluster: cluster}}), do: cluster
  defp insight_owner(_), do: nil
end
