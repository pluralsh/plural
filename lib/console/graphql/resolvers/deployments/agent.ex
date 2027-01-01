defmodule Console.GraphQl.Resolvers.Deployments.Agent do
  use Console.GraphQl.Resolvers.Deployments.Base
  import Absinthe.Resolution.Helpers, only: [on_load: 2]
  import Console.Deployments.Policies, only: [allow: 3]
  alias Console.Deployments.Agents
  alias Console.Deployments.Pr.Review
  alias Console.GraphQl.Resolvers.Deployments, as: Loader
  alias Console.Schema.{AgentRuntime, AgentRun, Cluster, AgentRunRepository}

  def agent_runtimes(args, %{context: %{current_user: user}}) do
    AgentRuntime.ordered()
    |> AgentRuntime.for_user(user)
    |> maybe_search(AgentRuntime, args)
    |> runtime_filters(args)
    |> paginate(args)
  end

  def agent_runtime(%{name: name}, %{context: %{cluster: cluster}}) when is_binary(name) do
    Agents.get_agent_runtime!(cluster.id, name)
    |> allow(cluster, :create)
  end

  def agent_runtime(%{name: name, cluster_id: cluster_id}, ctx) when is_binary(name) and is_binary(cluster_id) do
    Agents.get_agent_runtime!(cluster_id, name)
    |> allow(actor(ctx), :create)
  end

  def agent_runtime(%{id: id}, ctx) when is_binary(id) do
    Agents.get_agent_runtime!(id)
    |> allow(actor(ctx), :create)
  end

  def agent_runtime(_, _), do: {:error, "Must specify either name (with clusterId if using user authentication) or id"}

  def agent_run(%{id: id}, ctx) do
    Agents.get_agent_run!(id)
    |> allow(actor(ctx), :read)
  end

  # Ingest already charges the workbench for these tokens. Read its cumulative
  # counters here so workbench job completion never books the same usage again.
  def agent_run_usage(%{runner_type: :devbox, devbox_instance_session_id: id} = run, _, %{context: %{loader: loader}})
      when is_binary(id) do
    loader
    |> Dataloader.load(Loader, :devbox_instance_session, run)
    |> on_load(fn loader ->
      case Dataloader.get(loader, Loader, :devbox_instance_session, run) do
        %{usage: %{} = usage} -> {:ok, Map.take(usage, Console.Schema.AIUsage.fields())}
        _ -> {:ok, nil}
      end
    end)
  end
  def agent_run_usage(%AgentRun{usage: usage}, _, _), do: {:ok, usage}

  def agent_run_repositories(args, _) do
    AgentRunRepository.ordered()
    |> maybe_search(AgentRunRepository, args)
    |> paginate(args)
  end

  def session_runs(%{id: id}, args, _) do
    AgentRun.for_session(id)
    |> run_filters(args)
    |> paginate(args)
  end

  def agent_repository(%AgentRun{} = run, _, %{context: %{cluster: %{id: _}}}),
    do: {:ok, Agents.repository_url(run)}
  def agent_repository(%AgentRun{repository: repo}, _, _), do: {:ok, repo}

  def agent_scm_credentials(%AgentRun{} = run, _, %{context: %{cluster: cluster}}),
    do: Agents.scm_creds(run, cluster)
  def agent_scm_credentials(_, _, _),
    do: {:error, "SCM credentials can only be fetched by the runner cluster"}

  def agent_plural_creds(%AgentRun{} = run, _, %{context: %{cluster: %Cluster{} = cluster}}),
    do: Agents.plural_creds(run, cluster)
  def agent_plural_creds(_, _, _),
    do: {:error, "Plural credentials can only be fetched by the runner cluster"}

  def pending_agent_runs(%AgentRuntime{id: id, cluster_id: cid}, args, %{context: %{cluster: %Cluster{id: cid}}}) do
    AgentRun.for_runtime(id)
    |> AgentRun.for_status(:pending)
    |> paginate(args)
  end
  def pending_agent_runs(_, _, _), do: {:error, "Pending runs can only be fetched by its parent cluster"}

  def agent_runs(args, %{context: %{current_user: user}}) do
    AgentRun.ordered()
    |> AgentRun.for_user(user.id)
    |> run_filters(args)
    |> paginate(args)
  end

  def shared_agent_run(%{id: id}, %{context: %{current_user: user, loader: loader}}) do
    case Agents.get_agent_run!(id) do
      %AgentRun{shared: true, runner_type: :devbox} = run ->
        case Console.Devboxes.visible_run_binding(run, user) do
          %{devbox_instance_id: nil} ->
            loader
            |> Dataloader.load(Loader, :pull_requests, run)
            |> on_load(fn loader ->
              prs = Dataloader.get(loader, Loader, :pull_requests, run)
              {:ok, Console.Middleware.SharedRunSummary.new(run, prs)}
            end)
          visible -> {:ok, visible}
        end
      %AgentRun{shared: true} = run -> {:ok, run}
      _ -> {:error, "Agent run is not shared"}
    end
  end

  def devbox_agent_run_turn(%{id: id, key: key, prompt: prompt}, %{context: %{cluster: %Cluster{} = cluster}}),
    do: Console.Devboxes.AgentRuns.turn(id, key, prompt, cluster)

  def devbox_run_binding(%AgentRun{devbox_instance_id: nil}, _, _), do: {:ok, nil}
  def devbox_run_binding(run, _, %{context: %{loader: loader}, definition: %{schema_node: %{identifier: key}}} = ctx) do
    loader
    |> Dataloader.load(Loader, :devbox_instance, run)
    |> on_load(fn loader ->
      instance = Dataloader.get(loader, Loader, :devbox_instance, run)
      binding = Console.Devboxes.visible_run_binding(%{run | devbox_instance: instance}, actor(ctx))
      case {key, binding.devbox_instance} do
        {_, nil} -> {:ok, nil}
        {:devbox_workbench_id, instance} -> {:ok, instance.workbench_id}
        _ -> {:ok, Map.fetch!(binding, key)}
      end
    end)
  end

  def devbox_thread_run_id(thread, _, %{context: %{loader: loader}} = ctx) do
    loader
    |> Dataloader.load(Loader, :agent_run, thread)
    |> on_load(fn loader ->
      case {Dataloader.get(loader, Loader, :agent_run, thread), actor(ctx)} do
        {%AgentRun{shared: true, id: id}, %Console.Schema.User{scopes: scopes}} when scopes in [nil, []] -> {:ok, id}
        {%AgentRun{} = run, actor} ->
          case allow(run, actor, :read) do
            {:ok, _} -> {:ok, run.id}
            _ -> {:ok, nil}
          end
        _ -> {:ok, nil}
      end
    end)
  end

  def upsert_agent_runtime(%{attributes: attrs}, ctx),
    do: Agents.upsert_agent_runtime(attrs, fetch_cluster(attrs, ctx), actor(ctx))

  def delete_agent_runtime(%{id: id}, %{context: %{cluster: cluster}}),
    do: Agents.delete_agent_runtime(id, cluster)

  def update_agent_run(%{id: id, attributes: attrs}, %{context: %{cluster: cluster}}),
    do: Agents.update_agent_run(attrs, id, cluster)

  def cancel_agent_run(%{id: id}, %{context: %{current_user: user}}),
    do: Agents.cancel_agent_run(id, user)

  def approve_agent_run(%{id: id}, %{context: %{current_user: user}}),
    do: Agents.approve_agent_run(id, user)

  def create_agent_run(%{runtime_id: id, attributes: attrs}, %{context: %{current_user: user}}),
    do: Agents.create_agent_run(attrs, id, user)

  def create_agent_run_prompt(%{id: id, prompt: prompt} = args, %{context: %{current_user: user}}) do
    Agents.create_prompt(prompt, id, user, args[:attachments], args[:files])
  end

  def agent_pull_request(%{run_id: id, attributes: attrs}, %{context: %{current_user: user}}),
    do: Agents.agent_pull_request(attrs, id, user)

  def agent_pr_review(%{run_id: id, attributes: attrs}, %{context: %{current_user: user}}),
    do: Agents.agent_pr_review(Review.new(attrs), id, user)

  def update_agent_run_analysis(%{id: id, attributes: attrs}, %{context: %{current_user: user}}),
    do: Agents.update_analysis(attrs, id, user)

  def update_agent_run_todos(%{id: id, todos: todos}, %{context: %{current_user: user}}),
    do: Agents.update_todos(todos, id, user)

  def share_agent_run(%{id: id, shared: shared}, %{context: %{current_user: user}}),
    do: Agents.share_agent_run(id, shared, user)

  def create_agent_message(%{run_id: id, attributes: attrs}, %{context: %{cluster: cluster}}),
    do: Agents.create_agent_message(attrs, id, cluster)

  def agent_message_output(%{attributes: attrs}, %{context: %{cluster: cluster}}),
    do: Agents.message_output(attrs, cluster)

  def update_agent_message(%{id: id, attributes: attrs}, %{context: %{cluster: cluster}}),
    do: Agents.update_agent_message(attrs, id, cluster)

  def create_agent_run_upload(%{run_id: id, attributes: attrs}, %{context: %{cluster: cluster}}),
    do: Agents.agent_run_uploads(attrs, id, cluster)

  defp runtime_filters(query, args) do
    Enum.reduce(args, query, fn
      {:type, t}, q when not is_nil(t) -> AgentRuntime.for_type(q, t)
      _, q -> q
    end)
  end

  defp run_filters(query, args) do
    Enum.reduce(args, query, fn
      {:runtime_id, id}, q when not is_nil(id) -> AgentRun.for_runtime(q, id)
      {:status, status}, q when not is_nil(status) -> AgentRun.for_status(q, status)
      _, q -> q
    end)
  end
end
