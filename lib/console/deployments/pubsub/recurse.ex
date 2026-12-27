defimpl Console.PubSub.Recurse, for: Console.PubSub.GitRepositoryCreated do
  alias Console.Deployments.Git.Discovery
  def process(%{item: repo}), do: Discovery.start(repo)
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.PolicySampled do
  def process(%@for{ids: ids, input: input, result: {:ok, output}}) do
    Console.Buffers.PolicyEvaluation.submit(%{
      policy_ids: ids,
      input: input,
      output: output
    })
  end

  def process(_), do: :ok
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.ServiceComponentsUpdated do
  alias Console.Schema.{Service, ServiceComponent}
  alias Console.Deployments.{Services}

  def process(%{item: %Service{namespace: ns, deleted_at: del} = svc}) when not is_nil(del) do
    case Console.Repo.preload(svc, [:components]) do
      %Service{components: []} -> Services.hard_delete(svc)
      %Service{components: [%ServiceComponent{kind: "Namespace", name: ^ns}]} ->
        Services.hard_delete(svc)
      _ -> :ok
    end
  end
  def process(_), do: :ok
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.ServiceCreated do
  alias Console.Schema.Service
  alias Console.Deployments.Helm.Charts

  def process(%{item: %Service{} = svc}), do: Charts.get(svc)
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.ServiceUpdated do
  alias Console.Deployments.Global
  alias Console.Deployments.Helm.Charts
  alias Console.Schema.{User, Service, GlobalService}

  def process(%{item: %Service{} = item, actor: %User{}}) do
    Charts.get(item)
    case Console.Repo.preload(item, [:global_service]) do
      %Service{global_service: %GlobalService{} = global} ->
        {:global, Global.sync_clusters(global)}
      _ -> :ok
    end
  end
  def process(_), do: :ok
end

defimpl Console.PubSub.Recurse, for: [Console.PubSub.ClusterCreated, Console.PubSub.ClusterUpdated] do
  alias Console.Deployments.Global

  def process(%{item: cluster}), do: Global.sync_cluster(cluster)
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.ClusterPinged do
  alias Console.Schema.Cluster
  alias Console.Deployments.Global

  def process(%{item: %Cluster{distro_changed: true} = cluster}),
    do: Global.sync_cluster(cluster)
  def process(_), do: :ok
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.ClusterUpgradeCreated do
  alias Console.Deployments.Clusters

  def process(%{item: upgrade}),
    do: Task.Supervisor.async(Console.AI.TaskSupervisor, Console.AI.Agents.Upgrade, :exec, [upgrade])
end

defimpl Console.PubSub.Recurse, for: [Console.PubSub.GlobalServiceCreated, Console.PubSub.GlobalServiceUpdated] do
  alias Console.Deployments.Global

  def process(%{item: global}), do: Global.enqueue(global)
end

defimpl Console.PubSub.Recurse, for: [Console.PubSub.ManagedNamespaceCreated, Console.PubSub.ManagedNamespaceUpdated] do
  alias Console.Deployments.Global

  def process(%{item: ns}), do: Global.reconcile_namespace(ns)
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.ManagedNamespaceDeleted do
  alias Console.Deployments.Global

  def process(%{item: ns}), do: Global.drain_managed_namespace(ns)
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.ServiceHardDeleted do
  alias Console.Schema.{Service, Cluster}
  alias Console.Deployments.Clusters

  def process(%{item: %Service{cluster_id: id}}) do
    with {:cluster, %Cluster{deleted_at: del} = cluster} when not is_nil(del) <- {:cluster, Clusters.get_cluster(id)},
         {:draining, false} <- {:draining, Clusters.draining?(cluster)},
      do: Clusters.drained(cluster)
  end
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.AgentMigrationCreated do
  alias Console.Deployments.Clusters

  def process(%{item: migration}), do: Clusters.apply_migration(migration)
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.PipelineStageUpdated do
  alias Console.Deployments.Pipelines.Discovery

  def process(%{item: stage}) do
    Console.async_retry(fn -> Discovery.context(stage) end)
  end
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.PipelineGateUpdated do
  alias Console.Deployments.Pipelines
  alias Console.Schema.PipelineGate

  def process(%@for{item: %PipelineGate{type: :sentinel, sentinel_id: id} = gate}) when is_binary(id),
    do: Pipelines.run_sentinel(gate)
  def process(_), do: :ok
end

defimpl Console.PubSub.Recurse, for: [Console.PubSub.PullRequestCreated, Console.PubSub.PullRequestUpdated] do
  alias Console.Repo
  alias Console.Schema.{PullRequest, Stack, Service, GitRepository}
  alias Console.Deployments.{Stacks, Git.Discovery, Services, Agents, Workbenches}

  def process(%@for{item: %PullRequest{status: :merged, stack_id: id} = pr}) when is_binary(id) do
    with %PullRequest{stack: %Stack{} = stack} <- Repo.preload(pr, [stack: :repository]),
         _ <- sleep(stack.repository),
         _ <- Discovery.kick(stack.repository),
         {:ok, run} <- Stacks.poll(stack) do
      PullRequest.changeset(pr, %{stack_run_id: run.id})
      |> Repo.update()
    end
  end

  def process(%@for{item: %PullRequest{status: :merged, service_id: id} = pr}) when is_binary(id) do
    with %PullRequest{service: %Service{} = service} = pr <- Repo.preload(pr, [service: :repository]),
         _ <- sleep(service.repository),
         kick <- Services.kick(service),
         _ <- Workbenches.kick_workbench(pr),
      do: kick
  end

  def process(%@for{item: %PullRequest{stack_id: id} = pr}) when is_binary(id) do
    Console.debounce({:stack_pr, pr.id}, fn ->
      with %PullRequest{stack: %Stack{} = stack} = pr <- Repo.preload(pr, [stack: :repository]),
           _ <- sleep(stack.repository),
           _ <- Discovery.kick(stack.repository),
        do: Stacks.poll(Repo.get(PullRequest, pr.id))
    end, ttl: :timer.seconds(30))
  end

  def process(%@for{item: %PullRequest{agent_run_id: id, fresh: true} = pr}) when is_binary(id),
    do: Agents.pr_review(pr)

  def process(%@for{item: %PullRequest{devbox_instance_id: id, fresh: true} = pr}) when is_binary(id),
    do: Console.Devboxes.PullRequests.pr_review(pr)

  def process(_), do: :ok

  defp sleep(%GitRepository{pulled_at: pulled}) when not is_nil(pulled) do
    Timex.shift(pulled, seconds: 16)
    |> Timex.diff(Timex.now(), :milliseconds)
    |> case do
      s when s <= 0 -> :ok
      s when is_integer(s) -> :timer.sleep(s)
    end
  end
  defp sleep(_), do: :ok
end

defimpl Console.PubSub.Recurse, for: [Console.PubSub.StackCreated, Console.PubSub.StackUpdated] do
  alias Console.Deployments.Stacks

  def process(%{item: stack}), do: Stacks.poll(stack)
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.StackDeleted do
  alias Console.Deployments.Stacks

  def process(%{item: stack}), do: Stacks.create_run(stack, stack.sha, %{
    message: "destroying stack #{stack.name}",
    trigger: %{source: :destroy}
  })
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.StackRunUpdated do
  alias Console.Schema.{StackRun, PullRequest, StackState}
  alias Console.Deployments.Stacks
  alias Console.AI.Plan

  def process(%{item: %{dry_run: true, status: :pending_approval} = run}) do
    case Console.Repo.preload(run, [:pull_request, :state]) do
      %StackRun{pull_request: %PullRequest{}, state: %StackState{plan: p}} = run when is_binary(p) ->
        Stacks.post_comment(run)
        Plan.enqueue(run)
      _ -> :ok
    end
  end

  def process(%@for{item: %StackRun{status: :pending_approval} = run}) do
    Plan.enqueue(run)
    Stacks.stack_run_approval(run)
  end

  def process(%@for{item: %StackRun{pull_request_id: id, status: status} = run})
    when is_binary(id) and status != :queued do
    run = Console.Repo.preload(run, [:pull_request])
    Stacks.commit_status(run)
  end

  # def process(%{item: %{status: status} = run}) when status in ~w(pending running)a,
  #   do: Console.Deployments.Stacks.Discovery.runner(run)

  def process(_), do: :ok
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.StackRunCreated do
  alias Console.Schema.{Stack, StackRun, PullRequest}
  alias Console.Deployments.Stacks

  def process(%{item: run}) do
    case Console.Repo.preload(run, [:stack, :pull_request]) do
      %StackRun{pull_request: %PullRequest{} = pr} = run ->
        Stacks.dequeue(pr)
        run
      %StackRun{stack: %Stack{} = stack} = run ->
        Stacks.dequeue(stack)
        run
      _ -> run
    end
    |> maybe_status()
  end

  defp maybe_status(%StackRun{status: :queued}), do: :ok
  defp maybe_status(%StackRun{pull_request_id: id} = run) when is_binary(id) do
    run = Console.Repo.preload(run, [:pull_request])
    Stacks.commit_status(run)
  end
  defp maybe_status(_), do: :ok
end

defimpl Console.PubSub.Recurse, for: [Console.PubSub.StackRunCompleted] do
  alias Console.Schema.{Stack, StackRun, PullRequest}
  alias Console.Deployments.{Stacks, Workbenches}

  def process(%{item: %StackRun{id: id} = run}) do
    run = Console.Repo.preload(run, [:pull_request, :stack])
    maybe_status(run)

    case run do
      %StackRun{stack: %Stack{delete_run_id: ^id} = stack, status: :successful} ->
        Console.Repo.delete(stack)
      %StackRun{pull_request: %PullRequest{} = pr} = run ->
        Stacks.post_comment(run)
        Console.AI.Plan.enqueue(run)
        Stacks.dequeue(pr)
      %StackRun{stack: %Stack{} = stack} ->
        Workbenches.kick_workbench(run)
        Stacks.dequeue(stack)
    end
  end

  defp maybe_status(%StackRun{pull_request_id: id} = run) when is_binary(id),
    do: Stacks.commit_status(run)
  defp maybe_status(_), do: :ok
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.PreviewEnvironmentTemplateUpdated do
  alias Console.Repo
  alias Console.Deployments.Flows.Preview
  alias Console.Schema.{PreviewEnvironmentTemplate, PreviewEnvironmentInstance}

  def process(%{item: %PreviewEnvironmentTemplate{id: id}}) do
    PreviewEnvironmentInstance.for_template(id)
    |> Repo.all()
    |> Preview.preload_instance()
    |> Enum.each(&Preview.update_instance(&1, &1.pull_request))
  end
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.SentinelRunUpdated do
  alias Console.Deployments.Pipelines

  def process(%@for{item: run}), do: Pipelines.broadcast_gate(run)
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.SentinelRunCreated do
  def process(%@for{item: run}), do: Console.Pipelines.SentinelRun.Producer.kick(run)
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.SentinelRunJobUpdated do
  alias Console.Deployments.Sentinel.Impl.Job

  def process(%@for{item: job}), do: Job.publish(job)
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.AgentRunCreated do
  alias Console.Deployments.Agents

  def process(%@for{item: run}), do: Agents.agent_review_check(run)
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.AgentRunUpdated do
  alias Console.AI.Workbench.Activity
  alias Console.Deployments.Agents
  alias Console.Schema.AgentRun
  import Console.Schema.AgentRun, only: [is_terminal: 1]

  def process(%@for{item: %AgentRun{} = run}) do
    Activity.publish(run)

    case {maybe_review_check(run), Agents.record_repository(run)} do
      {{:error, _} = error, _} -> error
      {_, res} -> res
    end
  end

  defp maybe_review_check(%AgentRun{mode: :review, status: status} = run)
       when is_terminal(status),
       do: Agents.agent_review_check(run)
  defp maybe_review_check(_), do: :ok
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.AlertCreated do
  alias Console.Repo
  alias Console.Schema.Alert
  alias Console.Deployments.Workbenches
  require EEx

  def process(%@for{item: %Alert{state: :firing, state_changed: true, workbench_id: wid, id: id} = alert}) when is_binary(wid) do
    Console.debounce({:alert_created, wid, id}, fn ->
      alert = Repo.preload(alert, [:tags, :workbench_webhook, monitor: [user: :groups]])
      attrs = %{
        prompt: String.trim(prompt(alert: alert)),
        alert_id: id,
      }

      case alert.monitor || alert.workbench_webhook do
        nil ->
          {:error, "alert does not have a monitor or workbench webhook"}

        source ->
          Workbenches.create_workbench_bot_job(attrs, wid, source)
      end
    end, ttl: :timer.minutes(60))
  end
  def process(_), do: :ok

  EEx.function_from_file(:defp, :prompt, "priv/prompts/workbench/alert.md.eex", [:assigns])
end

defimpl Console.PubSub.Recurse, for: [Console.PubSub.IssueCreated, Console.PubSub.IssueUpdated] do
  alias Console.Schema.Issue
  alias Console.Deployments.Workbenches
  require EEx

  def process(%@for{item: %Issue{workbench_id: wid, id: id, status: :open, status_changed: true} = issue}) when is_binary(wid) do
    Console.debounce({:issue_created, wid, id}, fn ->
      issue = Console.Repo.preload(issue, [:workbench_webhook])
      # the webhook that brought the issue in is what runs it: one deleted since (its issues keep their workbench) runs
      # nothing more, as with alerts
      case issue.workbench_webhook do
        nil -> {:error, "issue #{id} no longer has a workbench webhook"}
        hook ->
          Workbenches.create_workbench_bot_job(%{
            prompt: String.trim(prompt(issue: issue)),
            issue_id: id,
          }, wid, hook)
      end
    end, ttl: :timer.minutes(60))
  end
  def process(_), do: :ok

    EEx.function_from_file(:defp, :prompt, "priv/prompts/workbench/issue.md.eex", [:assigns])
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.ClusterInsight do
  alias Console.Schema.Cluster
  alias Console.AI.Remediation

  def process(%{item: {%Cluster{} = cluster, _}}), do: Remediation.remediate(cluster)
  def process(_), do: :ok
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.WorkbenchJobActivityCreated do
  def process(%{item: %{type: :user} = activity}), do: Console.Pipelines.AI.Workbench.Producer.kick(activity)
  def process(_), do: :ok
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.WorkbenchJobActivityUpdated do
  alias Console.AI.Workbench.Activity
  alias Console.Schema.WorkbenchJobActivity
  import Console.Schema.WorkbenchJobActivity, only: [is_action: 1]
  alias Console.Deployments.Workbenches

  def process(%{item: %WorkbenchJobActivity{type: type, workbench_job_id: job_id} = activity}) when is_action(type) do
    Activity.publish(activity)

    case Workbenches.get_workbench_job(job_id) do
      %Console.Schema.WorkbenchJob{status: status} = job when status != :running ->
        with {:ok, job} <- Workbenches.resume_job(job) do
          Console.Pipelines.AI.Workbench.Producer.kick(job)
        end
      _ ->
        :ok
    end
  end
  def process(%{item: %WorkbenchJobActivity{} = activity}), do: Activity.publish(activity)
  def process(_), do: :ok
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.WorkbenchJobCreated do
  def process(%{item: job}), do: Console.Pipelines.AI.Workbench.Producer.kick(job)
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.WorkbenchEvalResultCreated do
  alias Console.Deployments.Workbenches
  alias Console.Schema.{User, WorkbenchEval, WorkbenchEvalResult, WorkbenchJob}

  def process(%@for{item: %WorkbenchEvalResult{} = result}) do
    result
    |> Console.Repo.preload([
      workbench_eval: [workbench: [bot_user: :groups]],
      workbench_job: [user: :groups]
    ])
    |> maybe_create_skill_job()
  end

  def process(_), do: :ok

  defp maybe_create_skill_job(%WorkbenchEvalResult{
         grade: grade,
         workbench_eval: %WorkbenchEval{
           automation: %{enabled: true, max_score: max_score, max_skills: max_skills} = automation,
           workbench: workbench
         },
         workbench_job: %WorkbenchJob{type: :job, user: %User{} = user}
       } = result)
       when is_integer(grade) and is_integer(max_score) and grade < max_score do
    Workbenches.workbench_eval_skill(
      result,
      automation_prompt(grade, max_score, max_skills, automation.instructions),
      workbench.bot_user || user
    )
  end

  defp maybe_create_skill_job(_), do: :ok

  defp automation_prompt(grade, max_score, max_skills, instructions) do
    """
    Assess the completed job and its evaluation for durable skill updates.

    The job scored #{grade}/10, below the configured automation threshold of #{max_score}.
    Prefer updating an existing skill. The workbench must never exceed #{max_skills} total skills;
    if it is already at that limit, do not create a new skill.

    Additional instructions:
    #{instructions || "No additional instructions were provided."}
    """
    |> String.trim()
  end
end

defimpl Console.PubSub.Recurse, for: Console.PubSub.WorkbenchQueuedPromptCreated do
  def process(%{item: prompt}), do: Console.Pipelines.AI.QueuedPrompt.Producer.kick(prompt)
end
