defmodule Console.Deployments.Stacks do
  use Console.Services.Base
  import Console.Deployments.Pr.Utils, only: [render_solid_raw: 2]
  import Console.Deployments.Policies
  import Console.Deployments.Stacks.Commands
  import Console.AI.Fixer.Base, only: [blacklist: 1]
  require Logger
  alias Console.PubSub
  alias Console.Deployments.{Services, Clusters, Settings, Git, Stacks.Stability, Tar}
  alias Console.Deployments.Git.Discovery
  alias Console.Deployments.Pr.Dispatcher
  alias Console.Services.Users
  alias Console.AI.{Provider, Tools.ApproveStack}
  alias Console.Deployments.Policy, as: PolicyEngine
  alias Console.Deployments.Policy.Input, as: PolicyInput
  alias Kazan.Apis.Batch.V1, as: BatchV1
  alias Console.Schema.{
    User,
    Cluster,
    Project,
    Stack,
    StackRun,
    StackState,
    RunStep,
    RunLog,
    GitRepository,
    PullRequest,
    ScmConnection,
    CustomStackRun,
    StackDefinition,
    StackCron,
    StackPolicy
  }

  @preloads [:environment, :files, :observable_metrics, :cron, :tags, :read_bindings, :write_bindings]
  @poll_preloads ~w(repository environment files)a
  @run_preloads [:definition, :project, :repository, :environment, :files, actor: :groups, stack_policies: :policy]
  @policy_run_attrs [:trigger, :changes, :policy_actor]
  @run_policy_denied_prefix "denied by stack policy: "

  @type error :: Console.error
  @type stack_resp :: {:ok, Stack.t} | error
  @type run_resp :: {:ok, StackRun.t} | error
  @type step_resp :: {:ok, RunStep.t} | error
  @type log_resp :: {:ok, RunLog.t} | error
  @type custom_resp :: {:ok, CustomStackRun.t} | error
  @type def_resp :: {:ok, StackDefinition.t} | error
  @type stack_policy_resp :: {:ok, StackPolicy.t} | error

  def count(), do: Repo.aggregate(Stack, :count)

  @spec get_stack!(binary) :: Stack.t
  def get_stack!(id), do: Repo.get!(Stack, id)

  @spec get_stack(binary) :: Stack.t | nil
  def get_stack(id), do: Repo.get(Stack, id)

  @spec get_stack_by_name(binary) :: Stack.t | nil
  def get_stack_by_name(name), do: Repo.get_by(Stack, name: name)

  @spec get_stack_by_name!(binary) :: Stack.t | nil
  def get_stack_by_name!(name), do: Repo.get_by!(Stack, name: name)
  def get_stack_policy!(id), do: Repo.get!(StackPolicy, id)
  def get_stack_policy(id), do: Repo.get(StackPolicy, id)

  @spec get_run!(binary) :: StackRun.t
  def get_run!(id), do: Repo.get!(StackRun, id)

  @spec get_run(binary) :: StackRun.t | nil
  def get_run(id), do: Repo.get(StackRun, id)

  @spec get_step!(binary) :: RunStep.t
  def get_step!(id), do: Repo.get!(RunStep, id)

  @spec get_custom_run!(binary) :: CustomStackRun.t | nil
  def get_custom_run!(id), do: Repo.get!(CustomStackRun, id)

  @spec get_definition!(binary) :: StackDefinition.t
  def get_definition!(id), do: Repo.get!(StackDefinition, id)

  @spec latest_run(binary) :: StackRun.t | nil
  def latest_run(stack_id) do
    StackRun.for_stack(stack_id)
    |> StackRun.wet()
    |> StackRun.ordered(desc: :id)
    |> StackRun.limit(1)
    |> Repo.one()
  end

  @doc """
  The most recent failed `StackRun` for a stack (same selection as `Console.AI.Fixer.Stack`).
  Preloads `errors` and `steps` with `logs` for each step.
  """
  @spec last_failed_run(binary) :: StackRun.t() | nil
  def last_failed_run(stack_id) do
    StackRun.for_stack(stack_id)
    |> StackRun.for_status(:failed)
    |> StackRun.ordered(desc: :id)
    |> StackRun.limit(1)
    |> Repo.one()
    |> case do
      %StackRun{} = run -> Repo.preload(run, [:errors, steps: :logs])
      nil -> nil
    end
  end

  def preloaded(%Stack{} = stack), do: Repo.preload(stack, @preloads)

  @spec authorized(binary, Cluster.t) :: run_resp
  def authorized(run_id, cluster) do
    get_run!(run_id)
    |> allow(cluster, :read)
  end

  @doc """
  Fetches temporary plural creds for use in the given stack run, to be set in the environment by the stack harness process.

  Only the cluster executing the run gets them, as they act as the run's actor.  Users get none rather than an error, since
  released clients (the terraform provider's stack run trigger for one) select them without using them.
  """
  @spec plural_creds(StackRun.t, User.t | Cluster.t | nil) :: {:ok, %{token: binary, url: binary} | nil} | error
  def plural_creds(%StackRun{} = run, %Cluster{} = cluster) do
    with {:ok, run} <- allow(run, cluster, :state),
      do: plural_creds(run)
  end
  def plural_creds(%StackRun{}, _), do: {:ok, nil}

  # The run's tools are handed this token once, the plural terraform provider for one, so it has to last as long as the run
  # can: the deployment operator ends a stack run job after 12 hours.  It stops verifying as soon as the run is over
  # anyway, the `run_id` claim being checked against a live run on every request.
  @plural_creds_ttl 12 * 60

  def plural_creds(%StackRun{} = run) do
    with {:actor, %StackRun{actor: %User{} = actor}} <- {:actor, Repo.preload(run, [:actor])},
         {:ok, token, _} <- Console.Guardian.encode_and_sign(actor, %{run_id: run.id}, ttl: {@plural_creds_ttl, :minute}) do
      {:ok, %{token: token, url: Console.graphql_endpoint()}}
    else
      {:actor, _} -> {:ok, nil}
      err -> err
    end
  end

  @doc """
  Generates remote state urls for supported tools (only terraform for now)
  """
  @spec state_urls(StackRun.t) :: %{terraform: map}
  def state_urls(%StackRun{stack_id: id}) do
    %{
      terraform: %{
        address: Services.api_url("v1/states/terraform/#{id}"),
        lock: Services.api_url("v1/states/terraform/#{id}/lock"),
        unlock: Services.api_url("v1/states/terraform/#{id}/unlock")
      }
    }
  end

  @doc """
  Creates a new stack if a user can write to its cluster
  """
  @spec create_stack(map, User.t) :: stack_resp
  def create_stack(attrs, %User{} = user) do
    %Stack{status: :queued}
    |> Stack.changeset(Settings.add_project_id(attrs))
    |> allow(user, :create)
    |> when_ok(:insert)
    |> notify(:create, user)
  end

  # a stack's runs execute on its cluster, so moving one there needs write access to the cluster, as creating it
  # there does (see the stack :create policy)
  defp validate_cluster(%Ecto.Changeset{} = cs, prev, user) do
    case Ecto.Changeset.get_field(cs, :cluster_id) do
      id when is_binary(id) and id != prev ->
        case allow(Clusters.get_cluster!(id), scoped_to(user, :cluster, :write), :write) do
          {:ok, _} -> {:ok, cs}
          _ -> {:error, "you need write access to a cluster to run a stack on it"}
        end
      _ -> {:ok, cs}
    end
  end

  @doc """
  Updates an existing stack and creates a new run if a runnable change occurred
  """
  @spec update_stack(map, binary, User.t) :: stack_resp
  def update_stack(attrs, id, %User{} = user) do
    start_transaction()
    |> add_operation(:stack, fn _ ->
      get_stack!(id)
      |> preloaded()
      |> allow(user, :write)
      |> when_ok(fn s ->
        Stack.changeset(s, Stability.stabilize(attrs, s))
        |> Stack.update_changeset()
      end)
      |> when_ok(&validate_cluster(&1, &1.data.cluster_id, user))
      |> when_ok(:update)
    end)
    |> add_operation(:run, fn
      %{stack: %Stack{runnable: true} = stack} ->
        trigger_run(stack.id, user)
        |> ignore_run_policy_deny()
      _ -> {:ok, nil}
    end)
    |> add_operation(:refetch, fn _ ->
      get_stack!(id)
      |> preloaded()
      |> ok()
    end)
    |> execute(extract: :refetch)
    |> notify(:update, user)
  end

  @doc """
  It can delete a stack if the user has write perms
  """
  @spec detach_stack(binary, User.t) :: stack_resp
  def detach_stack(id, %User{} = user) do
    get_stack!(id)
    |> allow(user, :write)
    |> when_ok(:delete)
    |> notify(:detach, user)
  end

  @doc """
  Schedules a stack to be destroyed
  """
  @spec delete_stack(binary, User.t) :: stack_resp
  def delete_stack(id, %User{} = user) do
    get_stack!(id)
    |> Stack.delete_changeset(%{deleted_at: Timex.now()})
    |> allow(user, :write)
    |> when_ok(:update)
    |> notify(:delete, user)
  end

  @doc """
  Reverts the deleted_at state of a stack
  """
  @spec restore_stack(binary, User.t) :: stack_resp
  def restore_stack(id, %User{} = user) do
    start_transaction()
    |> add_operation(:fetch, fn _ ->
      get_stack!(id)
      |> allow(user, :write)
    end)
    |> add_operation(:run, fn
      %{fetch: %Stack{delete_run_id: id}} when is_binary(id) ->
        get_run!(id)
        |> StackRun.changeset(%{status: :cancelled})
        |> Repo.update()
      _ -> {:ok, nil}
    end)
    |> add_operation(:update, fn %{fetch: %Stack{} = stack} ->
      stack
      |> Stack.delete_changeset(%{deleted_at: nil, delete_run_id: nil})
      |> allow(user, :write)
      |> when_ok(:update)
    end)
    |> execute(extract: :update)
  end

  @doc """
  Requires approval on all stacks in a project
  """
  @spec require_approval(binary, User.t) :: {:ok, integer} | error
  def require_approval(project_id, %User{} = user) do
    Settings.get_project!(project_id)
    |> allow(user, :write)
    |> when_ok(fn %Project{id: id} ->
      {count, _} =
        Stack.for_project(id)
        |> Repo.update_all(set: [approval: true, updated_at: DateTime.utc_now()])
      count
    end)
  end

  @doc "Creates a policy association for a stack. Requires stack write access and policy read access."
  @spec create_stack_policy(map, binary, User.t) :: stack_policy_resp
  def create_stack_policy(attrs, stack_id, %User{} = user) do
    start_transaction()
    |> add_operation(:stack, fn _ ->
      get_stack!(stack_id)
      |> allow(user, :write)
    end)
    |> add_operation(:stack_policy, fn _ ->
      %StackPolicy{stack_id: stack_id}
      |> StackPolicy.changeset(attrs)
      |> Repo.insert()
    end)
    |> add_operation(:policy, fn %{stack_policy: stack_policy} ->
      case stack_policy |> Repo.preload(:policy) |> Map.fetch!(:policy) do
        %{type: :stack} = policy -> allow(policy, user, :read)
        _ -> {:error, "stack policies require a stack policy"}
      end
    end)
    |> execute(extract: :stack_policy)
  end

  @doc "Updates a stack policy association. Requires stack write access and policy read access."
  @spec update_stack_policy(map, binary, User.t) :: stack_policy_resp
  def update_stack_policy(attrs, id, %User{} = user) do
    start_transaction()
    |> add_operation(:update, fn _ ->
      get_stack_policy!(id)
      |> Repo.preload(:policy)
      |> allow(user, :write)
      |> when_ok(&StackPolicy.changeset(&1, attrs))
      |> when_ok(:update)
    end)
    |> add_operation(:policy, fn %{update: stack_policy} ->
      stack_policy
      |> Repo.preload(:policy, force: true)
      |> Map.fetch!(:policy)
      |> allow(user, :read)
    end)
    |> execute(extract: :update)
  end

  @doc "Deletes a stack policy association. Requires stack write access."
  @spec delete_stack_policy(binary, User.t) :: stack_policy_resp
  def delete_stack_policy(id, %User{} = user) do
    get_stack_policy!(id)
    |> allow(user, :write)
    |> when_ok(:delete)
  end

  @doc "Deletes the specified policy association from a stack. Requires stack write access."
  @spec delete_stack_policy(binary, binary, atom, User.t) :: stack_policy_resp
  def delete_stack_policy(policy_id, stack_id, type, %User{} = user) do
    Repo.get_by!(StackPolicy, policy_id: policy_id, stack_id: stack_id, type: type)
    |> allow(user, :write)
    |> when_ok(:delete)
  end

  @doc """
  creates a new stack definition
  """
  @spec create_stack_definition(map, User.t) :: def_resp
  def create_stack_definition(attrs, %User{} = user) do
    %StackDefinition{}
    |> StackDefinition.changeset(attrs)
    |> allow(user, :write)
    |> when_ok(:insert)
  end

  @doc """
  updates a stack definition
  """
  @spec update_stack_definition(map, binary, User.t) :: def_resp
  def update_stack_definition(attrs, id, %User{} = user) do
    start_transaction()
    |> add_operation(:auth, fn _ ->
      get_definition!(id)
      |> allow(user, :write)
    end)
    |> add_operation(:update, fn %{auth: auth} ->
      auth
      |> StackDefinition.changeset(attrs)
      |> allow(user, :write)
      |> when_ok(:update)
    end)
    |> execute(extract: :update)
  end

  @doc """
  deletes a stack definition
  """
  @spec delete_stack_definition(binary, User.t) :: def_resp
  def delete_stack_definition(id, %User{} = user) do
    get_definition!(id)
    |> allow(user, :write)
    |> when_ok(:delete)
  end

  @doc """
  modifies rbac settings for this stack
  """
  @spec rbac(map, binary, User.t) :: stack_resp
  def rbac(attrs, stack_id, %User{} = user) do
    get_stack!(stack_id)
    |> Repo.preload([:read_bindings, :write_bindings])
    |> allow(user, :write)
    |> when_ok(&Stack.rbac_changeset(&1, attrs))
    |> when_ok(:update)
    |> notify(:update, user)
  end

  @doc """
  Updates basic attributes of a run, clusters and users are authorized to perform.
  Clusters cannot move a cancelled run out of the cancelled status.
  """
  @spec update_stack_run(map, binary, User.t | Cluster.t) :: run_resp
  def update_stack_run(attrs, id, actor) do
    start_transaction()
    |> add_operation(:run, fn _ ->
      run = get_run!(id)

      run
      |> Repo.preload([:state, :infracost_resources, violations: :causes])
      |> StackRun.update_changeset(preserve_cancellation(attrs, run, actor))
      |> allow(actor, :write)
      |> when_ok(:update)
    end)
    |> add_operation(:stack, &sync_stack_status(&1[:run]))
    |> execute()
    |> notify_stack_status()
    |> notify(:update)
  end

  @doc """
  Takes a given stack run, and restarts it if it's considered the latest run
  """
  @spec restart_run(StackRun.t | binary, User.t) :: run_resp
  def restart_run(%StackRun{dry_run: true}, _), do: {:error, "you cannot restart dry runs"}
  def restart_run(%StackRun{git: %{ref: ref}, message: msg, pull_request_id: nil} = run, %User{} = user) do
    with {:ok, run} <- allow(run, user, :write) do
      case Repo.preload(run, [:stack]) do
        %{stack: %Stack{sha: ^ref} = stack} ->
          create_run(stack, ref, %{message: msg, trigger: %{source: :restart}, policy_actor: user})
        _ -> {:error, "you can only restart the latest run for this stack"}
      end
    end
  end
  def restart_run(%StackRun{}, _),
    do: {:error, "you cannot restart a run that is not associated with a pull request"}
  def restart_run(id, %User{} = user) when is_binary(id) do
    get_run!(id)
    |> restart_run(user)
  end

  @doc """
  Posts a review comment for a completed pr stack run if possible
  """
  def post_comment(%StackRun{} = run) do
    run = Repo.preload(run, [:pull_request, :state, stack: :connection])
    case {run, scm_connection(run)}  do
      {%StackRun{
        id: id,
        stack_id: stack_id,
        status: status,
        state: %StackState{plan: plan},
        pull_request: %PullRequest{} = pr
      }, %ScmConnection{} = conn} when is_binary(plan) and status in ~w(pending_approval successful)a ->
        url = Console.url("/stacks/#{stack_id}/runs/#{id}")
        Dispatcher.review(conn, %{pr | comment_id: Console.deep_get(run, ~w(scm_state comment_id)a)}, pr_blob("stack_summary", plan: plan, link: url))
        |> save_comment(run, :comment_id)
      {%StackRun{
        id: id,
        stack_id: stack_id,
        status: :failed,
        pull_request: %PullRequest{} = pr
      }, %ScmConnection{} = conn} ->
        url = Console.url("/stacks/#{stack_id}/runs/#{id}")
        {logs, has_logs} = failed_job_logs(run)
        Dispatcher.review(
          conn,
          %{pr | comment_id: Console.deep_get(run, ~w(scm_state comment_id)a)},
          pr_blob("failed", link: url, logs: logs, has_logs: has_logs)
        )
        |> save_comment(run, :comment_id)
      {%StackRun{
        id: id,
        stack_id: stack_id,
        status: :successful,
        pull_request: %PullRequest{} = pr
      }, %ScmConnection{} = conn} ->
        url = Console.url("/stacks/#{stack_id}/runs/#{id}")
        Dispatcher.review(conn, %{pr | comment_id: Console.deep_get(run, ~w(scm_state comment_id)a)}, pr_blob("succeeded", link: url))
        |> save_comment(run, :comment_id)
      _ -> {:error, "cannot post review for this stack run"}
    end
  end

  @doc """
  Posts an AI-generated plan summary as a separate PR review comment.
  """
  def post_plan_comment(%StackRun{} = run, text) when is_binary(text) do
    run = Repo.preload(run, [:pull_request, stack: :connection])
    case {run, scm_connection(run)} do
      {%StackRun{
        id: id,
        stack_id: stack_id,
        pull_request: %PullRequest{} = pr
      }, %ScmConnection{} = conn} ->
        url = Console.url("/stacks/#{stack_id}/runs/#{id}")
        Dispatcher.review(
          conn,
          %{pr | comment_id: Console.deep_get(run, ~w(scm_state ai_comment_id)a)},
          pr_blob("insight", text: text, link: url)
        )
        |> save_comment(run, :ai_comment_id)
      _ -> {:error, "cannot post plan summary for this stack run"}
    end
  end

  defp save_comment({:ok, id}, %StackRun{} = run, field) when is_atom(field) do
    StackRun.changeset(run, %{scm_state: %{field => id}})
    |> Repo.update()
  end
  defp save_comment(err, _, _), do: err

  @doc """
  Updates the commit status for a given stack run
  """
  @spec commit_status(StackRun.t) :: :ok | Console.error
  def commit_status(%StackRun{git: %{ref: ref}, type: type} = run) do
    start_transaction()
    |> add_operation(:run, fn _ -> {:ok, Repo.locked(run)} end)
    |> add_operation(:persist, fn %{run: run} ->
      case {Repo.preload(run, [:pull_request]), scm_connection(run)} do
        {%StackRun{pull_request: %PullRequest{} = pr, check_id: check_id}, %ScmConnection{} = conn} ->
          status = _commit_status(run)
          Dispatcher.commit_status(conn, pr, check_id, status, %{
            url: Console.url("/stacks/#{run.stack_id}/runs/#{run.id}"),
            sha: ref,
            name: "Plural: #{type} plan",
            description: "Plan Status: #{status}",
            summary: "View full details here: #{Console.url("/stacks/#{run.stack_id}/runs/#{run.id}")}",
          })
          |> maybe_persist(run)
        _ -> {:ok, %{}}
      end
    end)
    |> execute(extract: :persist)
  end

  defp maybe_persist({:ok, id}, %StackRun{} = run) when is_binary(id) do
    StackRun.changeset(run, %{check_id: id})
    |> Repo.update()
  end
  defp maybe_persist(err, _), do: err

  defp _commit_status(%StackRun{dry_run: true, status: :pending_approval}), do: :successful
  defp _commit_status(%StackRun{status: status}), do: status

  defp scm_connection(%StackRun{} = run) do
    case {run, Settings.fetch()} do
      {%StackRun{stack: %{connection: %ScmConnection{} = conn}}, _} -> conn
      {_, %{stacks: %{connection_id: conn_id}}} when is_binary(conn_id) ->
        Git.get_scm_connection(conn_id)
      _ -> Git.default_scm_connection()
    end
  end

  defp pr_blob(type, assigns) do
    Path.join([:code.priv_dir(:console), "pr", "#{type}.md.eex"])
    |> EEx.eval_file(assigns: assigns)
  end

  @spec failed_job_logs(StackRun.t) :: {binary, boolean}
  def failed_job_logs(%StackRun{id: id}) do
    RunStep.for_run(id)
    |> RunStep.failing()
    |> RunStep.with_limit(1)
    |> Repo.one()
    |> Repo.preload([:logs])
    |> case do
      %RunStep{logs: logs} -> {Enum.map(logs, & &1.logs) |> Enum.join(""), true}
      nil -> {"{no logs found}", false}
    end
  end

  @doc """
  It terminates a run in a completed state, and if successful, persists output/state information to the stack.
  Clusters cannot move a cancelled run out of the cancelled status.
  """
  @spec complete_stack_run(map, binary, User.t | Cluster.t) :: run_resp
  def complete_stack_run(attrs, id, actor) do
    start_transaction()
    |> add_operation(:run, fn _ ->
      run = get_run!(id)

      run
      |> Repo.preload([:state, :output, :errors, :stack, :infracost_resources, violations: :causes])
      |> StackRun.complete_changeset(preserve_cancellation(attrs, run, actor))
      |> allow(actor, :write)
      |> when_ok(:update)
    end)
    |> add_operation(:stack, &sync_stack_status(&1[:run]))
    |> execute()
    |> notify_stack_status()
    |> notify(:complete)
  end

  # the harness only polls for cancellation, so its in-flight status writes can race a user's cancel
  defp preserve_cancellation(attrs, %StackRun{status: :cancelled}, %Cluster{}),
    do: Map.delete(attrs, :status)
  defp preserve_cancellation(attrs, _, _), do: attrs

  defp sync_stack_status(%StackRun{dry_run: false, status: :successful} = run) do
    %{state: state, output: output, stack: stack} = Repo.preload(run, [:state, :output, :stack])
    Repo.preload(stack, [:state, :output])
    |> Stack.complete_changeset(add_stack_state(%{
      status: :successful,
      last_successful: run.git.ref,
      output: Enum.map(output, &Map.take(&1, ~w(name value secret)a))
    }, state))
    |> Repo.update()
  end
  defp sync_stack_status(%StackRun{dry_run: false} = run) do
    get_stack!(run.stack_id)
    |> Stack.complete_changeset(%{status: run.status})
    |> Repo.update()
  end
  defp sync_stack_status(_), do: {:ok, %{}}

  defp add_stack_state(attrs, %{} = state) do
    state =
      Console.clean(state)
      |> Map.drop(~w(run_id insight)a)
    Map.put(attrs, :state, state)
  end
  defp add_stack_state(attrs, _), do: attrs

  @doc """
  Approves a stack run, only possible if user has write perms
  """
  @spec approve_stack_run(binary, User.t) :: run_resp
  def approve_stack_run(id, %User{} = user) do
    get_run!(id)
    |> StackRun.approve_changeset(%{approver_id: user.id, approved_at: Timex.now()})
    |> allow(user, :write)
    |> when_ok(:update)
    |> notify(:update)
  end

  @doc """
  Approves, cancels, or defers a pending stack run. Stack policies take priority over AI approval:
  deny cancels, approve approves, and defer (or no decision) continues to AI when configured.
  """
  @spec stack_run_approval(StackRun.t) :: run_resp | :ok
  def stack_run_approval(%StackRun{status: :pending_approval, approver_id: nil} = run) do
    run = Repo.preload(run, [
      :state,
      :repository,
      :infracost_resources,
      :environment,
      :files,
      actor: :groups,
      violations: :causes,
      stack: [:project, :repository, stack_policies: :policy]
    ])

    case maybe_policy_approval(run) do
      {:decide, approval} -> handle_approval(run, approval, :policy)
      :continue -> maybe_ai_approval(run)
      {:error, _} = err ->
        Logger.error("Failed to evaluate stack policies for run #{run.id}: #{inspect(err)}")
        err
    end
  end
  def stack_run_approval(_), do: :ok

  defp maybe_policy_approval(%StackRun{stack: %Stack{stack_policies: [_ | _] = stack_policies}} = run) do
    stack_policies
    |> Enum.filter(& &1.type in [nil, :approval])
    |> Enum.map(& &1.policy)
    |> case do
      [_ | _] = policies ->
        with {:ok, engine, path} <- PolicyEngine.compile_policies(:stack, policies),
             {:ok, result} <- PolicyEngine.eval_policy(engine, PolicyInput.stack_approval(run), Enum.map(policies, & &1.id), path) do
          case result do
            %{"deny" => [_ | _] = denials} ->
              {:decide, %{result: :rejected, reason: PolicyEngine.policy_reason(denials, "denied by stack policy")}}
            %{"approve" => [_ | _] = approvals} ->
              {:decide, %{result: :approved, reason: PolicyEngine.policy_reason(approvals, "approved by stack policy")}}
            _ -> :continue
          end
        end
      _ -> :continue
    end
  end
  defp maybe_policy_approval(_), do: :continue

  defp maybe_ai_approval(%StackRun{
    type: :terraform,
    configuration: %Stack.Configuration{
      ai_approval: %Stack.Configuration.AiApproval{
        enabled: true, git: git, file: file
      }
    }
  } = run) do
    with true <- Provider.enabled?(),
         %StackRun{repository: %GitRepository{} = repo, state: %StackState{plan: p}} when is_binary(p) <- run,
         {:ok, f} <- Discovery.fetch(repo, git),
         {:ok, files} <- Tar.tar_stream(f),
         {_, rules} <- Enum.find(files, fn {k, _} -> k == file end) do
      [
        {:user, "I've been given the following terraform plan, determine if its safe to merge given the various rules provided"},
        {:user, "here is the terraform plan:"},
        {:user, "```terraform\n#{p}\n```"},
        {:user, "Here are the rules for approval:\n\n#{rules}"}
      ]
      |> Provider.simple_tool_call(ApproveStack)
      |> case do
        {:ok, %ApproveStack{} = approval} -> handle_approval(run, approval, :ai)
        err -> err
      end
    else
      {:error, _} = err -> err
      _ -> :ok
    end
  end
  defp maybe_ai_approval(_), do: :ok

  defp handle_approval(%StackRun{} = run, %{reason: reason, result: result}, source) do
    StackRun.update_changeset(run, %{approval_result: %{reason: reason, result: result}})
    |> approval_decision(run, result, source)
    |> Repo.update()
    |> case do
      {:ok, %StackRun{status: s, approver_id: id} = run} when s == :cancelled or is_binary(id) ->
        handle_notify(PubSub.StackRunUpdated, run)
      res -> res
    end
  end

  defp approval_decision(cs, %StackRun{configuration: %{ai_approval: %{ignore_cancel: true}}}, :rejected, :ai),
    do: cs
  defp approval_decision(cs, _, :approved, _) do
    bot = %{Users.get_bot!("console") | roles: %{admin: true}}
    StackRun.approve_changeset(cs, %{approver_id: bot.id, approved_at: Timex.now()})
  end
  defp approval_decision(cs, _, :rejected, _),
    do: StackRun.update_changeset(cs, %{status: :cancelled})
  defp approval_decision(cs, _, _, _), do: cs

  @doc """
  Updates run step attributes, only achievable by a cluster
  """
  @spec update_run_step(map, binary, Cluster.t) :: step_resp
  def update_run_step(attrs, id, %Cluster{} = cluster) do
    get_step!(id)
    |> RunStep.update_changeset(attrs)
    |> allow(cluster, :write)
    |> when_ok(:update)
    |> notify(:update)
  end

  @doc """
  Add logs to a run step, only clusters are authorized
  """
  @spec add_run_logs(map, binary, Cluster.t) :: log_resp
  def add_run_logs(attrs, id, %Cluster{} = cluster) do
    %RunLog{step_id: id}
    |> RunLog.changeset(attrs)
    |> allow(cluster, :write)
    |> when_ok(:insert)
    |> notify(:create)
  end

  defp lock(%Stack{id: id}) do
    start_transaction()
    |> add_operation(:fetch, fn _ ->
      Stack.lock()
      |> Repo.get(id)
      |> ok()
    end)
    |> add_operation(:lock, fn
      %{fetch: %Stack{locked_at: l} = s} when not is_nil(l) ->
        Timex.now()
        |> Timex.shift(minutes: -1)
        |> Timex.after?(l)
        |> case do
          true -> {:ok, s}
          _ -> {:error, "stack is locked for update"}
        end
      %{fetch: %Stack{} = s} ->
        Stack.lock_changeset(s, %{locked_at: Timex.now()})
        |> Repo.update()
    end)
    |> execute(extract: :lock)
  end

  defp unlock(%Stack{} = s) do
    Stack.lock_changeset(s, %{locked_at: nil})
    |> Stack.next_poll_changeset(s.interval)
    |> Repo.update()
  end

  defp unlock(res, %Stack{} = s) do
    unlock(s)
    res
  end

  @doc """
  Polls a stack's git repo and creates a run if there's a new commit
  """
  @spec poll(Stack.t | PullRequest.t) :: run_resp
  def poll(%Stack{delete_run_id: id}) when is_binary(id),
    do: {:error, "stack is deleting"}

  def poll(%Stack{polled_sha: ps} = stack) do
    with {:ok, %Stack{sha: sha, git: git} = stack} <- lock(stack) do
      %{repository: repo} = stack = Repo.preload(stack, @poll_preloads)
      on_new_sha(repo, git.ref, sha, ps, fn new_sha ->
        case new_changes(repo, git, sha, new_sha) do
          {:ok, new_sha, msg, email, changes} ->
           create_run(stack, new_sha, %{
             message: msg,
             committer: email,
             changes: changes,
             trigger: %{source: :git}
           })
          err ->
            add_polled_sha(stack, new_sha)
            err
        end
      end)
      |> unlock(stack)
    end
  end

  def poll(%PullRequest{sha: sha, polled_sha: ps, ref: ref, stack_id: id} = pr) when is_binary(id) do
    %{stack: %{repository: repo} = stack} = pr = Repo.preload(pr, [stack: @poll_preloads])
    on_new_sha(repo, ref, sha, ps, fn new_sha ->
      case new_changes(repo, stack.git, sha, new_sha) do
        {:ok, new_sha, msg, email, changes} ->
          start_transaction()
          |> add_operation(:run, fn _ ->
            create_run(stack, new_sha, %{
              pull_request_id: pr.id,
              message: msg,
              committer: email,
              dry_run: true,
              changes: changes,
              trigger: %{source: :pr}
            })
          end)
          |> add_operation(:pr, fn _ ->
            Ecto.Changeset.change(pr, %{sha: new_sha})
            |> PullRequest.next_poll_changeset(stack.interval)
            |> Repo.update()
          end)
          |> execute(extract: :run)
        err ->
          PullRequest.next_poll_changeset(pr, stack.interval)
          |> add_polled_sha(new_sha)
          err
      end
    end)
    |> case do
      {:error, _} = err ->
        PullRequest.next_poll_changeset(pr, stack.interval)
        |> Repo.update()
        err
      pass -> pass
    end
  end
  def poll(_), do: {:error, "invalid parent"}


  defp on_new_sha(repo, ref, sha, ps, fun) do
    case Discovery.sha(repo, ref) do
      {:ok, ^ps} -> {:error, "this sha has already been polled"}
      {:ok, ^sha} -> {:error, "no new commit in repo for branch #{ref}"}
      {:ok, found} -> fun.(found)
      err -> err
    end
  end

  defp add_polled_sha(record, sha) do
    Ecto.Changeset.change(record, %{polled_sha: sha})
    |> Repo.update()
  end

  defp new_changes(repo, %{folder: folder}, sha1, sha2) do
    case Discovery.changes(repo, sha1, sha2, folder) do
      {:ok, [_ | _] = files, msg, email} -> {:ok, sha2, msg, email, files}
      {:ok, :pass, msg, email} -> {:ok, sha2, msg, email, []}
      _ -> {:error, "no changes within #{folder}"}
    end
  end

  @doc """
  Spawns a new run in response to a stack cron being executable
  """
  @spec spawn_cron(StackCron.t) :: run_resp
  def spawn_cron(%StackCron{auto_approve: approve} = cron) do
    %{stack: stack} = Repo.preload(cron, [stack: @poll_preloads])
    attrs = maybe_merge_overrides(%{
      message: "cron run for #{stack.name}",
      approval: stack.approval || approve,
      trigger: %{source: :cron}
    }, cron)

    start_transaction()
    |> add_operation(:run, fn _ ->
      create_run(stack, cron_ref(cron, stack), attrs)
      |> ok_or_policy_deny()
    end)
    |> add_operation(:cron, fn _ -> stamp_cron(cron) end)
    |> execute(extract: :run)
    |> unwrap_policy_deny()
  end

  defp cron_ref(%StackCron{track_ref: true}, %Stack{git: %{ref: ref}}), do: ref
  defp cron_ref(_, %Stack{sha: sha}), do: sha

  defp stamp_cron(%StackCron{} = cron) do
    StackCron.changeset(cron, %{last_run_at: Timex.now()})
    |> Repo.update()
  end

  defp maybe_merge_overrides(attrs, %StackCron{overrides: %StackCron.ConfigurationOverrides{} = overrides}) do
    Map.put(attrs, :configuration, Console.mapify(overrides))
  end
  defp maybe_merge_overrides(attrs, _), do: attrs

  @default_run_name "Custom stack run"

  @doc """
  Creates an ad-hoc command run w/in the stack's execution context
  """
  @spec create_custom_run(Stack.t, [map], binary, map | nil, User.t) :: run_resp
  def create_custom_run(stack, commands, name \\ @default_run_name, ctx \\ nil, user)
  def create_custom_run(%Stack{id: id, sha: sha} = stack, commands, name, ctx, %User{} = user) do
    steps =
      Enum.with_index(commands, &Map.merge(&1, %{index: &2, stage: infer_stage(&1), status: :pending, name: "cmd #{&2}"}))
      |> template_cmds(ctx)

    start_transaction()
    |> add_operation(:stack, fn _ ->
      stack
      |> Repo.preload(@run_preloads)
      |> allow(user, :write)
    end)
    |> add_operation(:run, fn %{stack: stack} ->
      after_run_policy(stack, sha, custom_run_policy_attrs(user, name), fn ->
        %StackRun{stack_id: id, status: :queued}
        |> StackRun.changeset(
          stack_attrs(stack, sha)
          |> Map.put(:message, name || @default_run_name)
          |> Map.put(:steps, steps)
        )
        |> Repo.insert()
      end)
      |> ok_or_policy_deny()
    end)
    |> execute(extract: :run)
    |> unwrap_policy_deny()
    |> notify(:create)
  end
  def create_custom_run(stack_id, commands, name, ctx, user) when is_binary(stack_id) do
    get_stack!(stack_id)
    |> create_custom_run(commands, name, ctx, user)
  end

  defp infer_stage(%{approve: true}), do: :apply
  defp infer_stage(_), do: :init

  defp template_cmds(commands, ctx) when is_map(ctx) do
    Enum.map(commands, fn %{args: args} = cmd ->
      args = Enum.map(args, fn arg ->
        case render_solid_raw(arg, ctx) do
          {:ok, arg} -> arg
          {:error, err} ->
            raise Console.InternalException, message: "Failed to template #{arg}, error: #{err}"
        end
      end)
      Map.put(cmd, :args, args)
    end)
  end
  defp template_cmds(commands, _), do: commands

  @doc """
  Creates a fresh run from the last sha of the stack
  """
  @spec trigger_run(binary, User.t) :: run_resp
  def trigger_run(stack_id, %User{} = user) do
    start_transaction()
    |> add_operation(:stack, fn _ ->
      get_stack!(stack_id)
      |> allow(user, :write)
    end)
    |> add_operation(:run, fn %{stack: stack} ->
      case latest_run(stack.id) do
        %StackRun{git: %{ref: sha}, destroy: true} ->
          create_run(stack, sha, manual_run_attrs(user, "Manually triggered run for commit #{sha}"))
        %StackRun{git: %{ref: sha}, message: msg} ->
          create_run(stack, sha, manual_run_attrs(user, msg))
        _ -> poll(stack)
      end
      |> ok_or_policy_deny()
    end)
    |> execute(extract: :run)
    |> unwrap_policy_deny()
  end

  @doc """
  Creates a new run for the stack with the given sha and optional additional attrs
  """
  @spec create_run(Stack.t, binary) :: run_resp
  def create_run(%Stack{} = stack, sha, attrs \\ %{}) do
    stack = Repo.preload(stack, @run_preloads)
    after_run_policy(stack, sha, attrs, fn -> insert_run(stack, sha, attrs) end)
  end

  defp after_run_policy(stack, sha, attrs, fun) do
    stack
    |> maybe_policy_run(sha, attrs)
    |> after_run_policy_result(stack, fun)
  end

  defp after_run_policy_result(:continue, _, fun), do: fun.()
  defp after_run_policy_result({:deny, reason}, _, _),
    do: {:error, "#{@run_policy_denied_prefix}#{reason}"}
  defp after_run_policy_result({:error, err}, stack, fun) do
    Logger.error("Failed to evaluate stack run policies for stack #{stack.id}: #{inspect(err)}")
    fun.()
  end

  defp insert_run(%Stack{} = stack, sha, attrs) do
    start_transaction()
    |> add_operation(:run, fn _ ->
      %StackRun{stack_id: stack.id, status: :queued}
      |> StackRun.changeset(
        stack_attrs(stack, sha)
        |> Map.put(:destroy, not is_nil(stack.deleted_at))
        |> Map.put(:steps, commands(stack, !!attrs[:dry_run]))
        |> DeepMerge.deep_merge(Map.drop(attrs, @policy_run_attrs))
      )
      |> Repo.insert()
    end)
    |> add_operation(:stack, fn %{run: run} ->
      Stack.sha_changeset(stack, sha_attrs(run, sha))
      |> Stack.delete_changeset(delete_run(stack, run))
      |> Repo.update()
    end)
    |> execute()
    |> notify_stack_status()
    |> notify(:create)
  end

  defp maybe_policy_run(%Stack{stack_policies: policies} = stack, sha, attrs)
       when is_list(policies) do
    run_policies(policies)
    |> eval_run_policies(stack, sha, attrs)
  end
  defp maybe_policy_run(_, _, _), do: :continue

  defp run_policies(policies) do
    Enum.flat_map(policies, fn
      %{type: :run, policy: policy} when not is_nil(policy) -> [policy]
      _ -> []
    end)
  end

  defp eval_run_policies([], _, _, _), do: :continue
  defp eval_run_policies(policies, stack, sha, attrs) do
    with {:ok, engine, path} <- PolicyEngine.compile_policies(:stack, policies),
         {:ok, result} <- PolicyEngine.eval_policy(
           engine,
           PolicyInput.stack_run(stack, sha, attrs, policy_actor(attrs, stack)),
           Enum.map(policies, & &1.id),
           path
         ) do
      deny_run_result(result)
    end
  end

  defp deny_run_result(%{"deny" => [_ | _] = denials}),
    do: {:deny, PolicyEngine.policy_reason(denials, "denied by stack policy")}
  defp deny_run_result(_), do: :continue

  defp policy_actor(%{policy_actor: %User{} = user}, _), do: Repo.preload(user, :groups)
  defp policy_actor(_, %Stack{actor: actor}), do: actor

  defp manual_run_attrs(%User{} = user, message) do
    %{message: message, trigger: %{source: :manual}, policy_actor: user}
  end

  defp custom_run_policy_attrs(%User{} = user, name) do
    %{message: name || @default_run_name, trigger: %{source: :custom}, policy_actor: user}
  end

  defp ignore_run_policy_deny({:error, @run_policy_denied_prefix <> _}), do: {:ok, nil}
  defp ignore_run_policy_deny(res), do: res

  defp ok_or_policy_deny({:error, @run_policy_denied_prefix <> _} = err), do: {:ok, err}
  defp ok_or_policy_deny(res), do: res

  defp unwrap_policy_deny({:ok, {:error, @run_policy_denied_prefix <> _} = err}), do: err
  defp unwrap_policy_deny(res), do: res

  @run_attrs ~w(approval variables actor_id workdir manage_state dry_run configuration type environment files job_spec policy_engine repository_id cluster_id)a

  defp stack_attrs(%Stack{} = stack, sha) do
    Repo.preload(stack, [:environment, :files])
    |> Map.take(@run_attrs)
    |> Map.put(:configuration, ensure_configuration(stack))
    |> Console.clean()
    |> Map.update(:environment, [], fn env -> Enum.map(env, &Map.delete(&1, :stack_id)) end)
    |> Map.update(:files, [], fn files -> Enum.map(files, &Map.delete(&1, :stack_id)) end)
    |> Map.put(:git, %{ref: sha, folder: stack.git.folder})
  end

  defp ensure_configuration(
    %Stack{
      definition: %StackDefinition{configuration: %Stack.Configuration{} = def_conf},
      configuration: conf
    }
  ) do
    (conf || %{})
    |> Map.put_new(:image, def_conf.image)
    |> Map.put_new(:tag, def_conf.tag)
  end
  defp ensure_configuration(%Stack{configuration: configuration}), do: configuration

  defp sha_attrs(%StackRun{dry_run: true}, _sha), do: %{}
  defp sha_attrs(%StackRun{}, sha), do: %{sha: sha}

  defp delete_run(%Stack{deleted_at: d}, %{id: id}) when not is_nil(d),
    do: %{delete_run_id: id}
  defp delete_run(_, _), do: %{}

  @doc """
  Fetches a file handle to the tarball for a stack run
  """
  @spec digest(StackRun.t) :: {:ok, binary} | error
  def digest(%StackRun{} = run) do
    case Repo.preload(run, [:repository]) do
      %{repository: %GitRepository{} = repo, git: git} -> Discovery.digest(repo, git)
      _ -> {:error, "could not resolve repository for run"}
    end
  end

  @doc """
  Fetches a file handle to the tarball for a stack run
  """
  @spec tarstream(StackRun.t) :: {:ok, File.t} | error
  def tarstream(%StackRun{} = run) do
    run = Repo.preload(run, [:repository])
    with {:ok, base} <- base_tarball(run) do
      case policy_tarball(run) do
        {:ok, policy} -> merge_custom_policies(base, policy)
        :ignore -> {:ok, base}
        err -> err
      end
    end
  end

  defp base_tarball(%StackRun{repository: %GitRepository{} = repo, git: git}), do: Discovery.fetch(repo, git)
  defp base_tarball(_), do: {:error, "could not resolve repository for run"}

  defp policy_tarball(%StackRun{policy_engine: %Stack.PolicyEngine{
    custom_policies: true,
    repository_id: id,
    git: git
  }}) do
    case Git.get_repository(id) do
      %GitRepository{} = repo -> Discovery.fetch(repo, git)
      _ -> {:error, "could not resolve repository for custom policies"}
    end
  end
  defp policy_tarball(_), do: :ignore

  defp merge_custom_policies(base, policy) do
    with {:ok, policy_stream} <- Tar.tar_stream(policy) do
      Map.new(policy_stream, fn {k, v} -> {Path.join([".plural", "policies", k]), v} end)
      |> then(&Tar.splice(base, &1))
    end
  end

  @doc """
  Fetches the contents of all files in a stack's git tarball
  """
  @spec stack_files(binary, User.t) :: {:ok, [%{path: binary, content: binary}]} | error
  def stack_files(id, %User{} = user) do
    stack = get_stack!(id)
    with {:ok, stack} <- allow(stack, user, :write),
         %{repository: %GitRepository{} = repo} <- Repo.preload(stack, [:repository]),
         {:ok, f} <- Discovery.fetch(repo, stack.git),
         {:ok, contents} <- Tar.tar_stream(f) do
      Enum.filter(contents, fn {k, _} -> !blacklist(k) end)
      |> Enum.map(fn {k, v} -> %{path: k, content: v} end)
      |> ok()
    end
  end

  @doc """
  Adds errors to a stack run, used mostly in failed tarball fetches
  """
  @spec add_errors(StackRun.t, [map]) :: run_resp
  def add_errors(%StackRun{} = run, errors) do
    Repo.preload(run, [:errors])
    |> StackRun.update_changeset(%{errors: errors})
    |> Repo.update()
  end

  @doc """
  Determines if the stack or stack pr has a run in progress
  """
  @spec running?(Stack.t | PullRequest.t) :: boolean
  def running?(parent) do
    filter(parent)
    |> StackRun.running()
    |> Repo.exists?()
  end

  defp filter(%Stack{id: id}) do
    StackRun.for_stack(id)
    |> StackRun.wet()
  end

  defp filter(%PullRequest{stack_id: sid, id: id}) do
    StackRun.for_stack(sid)
    |> StackRun.for_pr(id)
    |> StackRun.dry()
  end

  @doc """
  Checks to see if a stack run can be dequeued (all runs before it have terminated), and marks
  it as pending.
  """
  @spec dequeue(Stack.t | PullRequest.t) :: run_resp
  def dequeue(parent) do
    unless running?(parent) do
      filter(parent)
      |> StackRun.for_status(:queued)
      |> StackRun.ordered(asc: :id)
      |> StackRun.limit(1)
      |> Repo.one()
      |> case do
        nil -> {:error, "no pending runs"}
        %StackRun{} = run ->
          Ecto.Changeset.change(run, %{status: :pending})
          |> Repo.update()
          |> notify(:update)
      end
    else
      {:error, "stack is currently running"}
    end
  end

  @doc """
  Ensure the stacks repo has been recently pulled and poll for a new run if so
  """
  @spec kick(binary | Stack.t | PullRequest.t, User.t) :: stack_resp
  def kick(%Stack{} = stack, %User{} = user) do
    with {:ok, stack} <- allow(stack, user, :write),
         stack <- Repo.preload(stack, [:repository]),
         _ <- Discovery.kick(stack.repository),
      do: poll(stack)
  end

  def kick(%PullRequest{} = pr, %User{} = user) do
    with %PullRequest{stack: %Stack{} = s} = pr <- Repo.preload(pr, [stack: :repository]),
         {:ok, stack} <- allow(s, user, :write),
         _ <- Discovery.kick(stack.repository) do
      poll(pr)
    else
      %PullRequest{} -> {:error, "pull request is not attached to a stack"}
      err -> err
    end
  end

  def kick(id, user) when is_binary(id),
    do: kick(get_stack!(id), user)

  @doc """
  Fetches the k8s job resource from the stack runs configured cluster via KAS
  """
  @spec run_job(StackRun.t) :: {:ok, BatchV1.Job.t} | error
  def run_job(%StackRun{job_ref: %{namespace: ns, name: name}} = run) do
    %{cluster: cluster} = Repo.preload(run, [:cluster])
    Clusters.control_plane(cluster)
    |> Kube.Utils.save_kubeconfig()

    BatchV1.read_namespaced_job!(ns, name)
    |> Kube.Utils.run()
  end
  def run_job(_), do: {:ok, nil}

  @doc """
  Adds a new custom stack run reference to a given stack
  """
  @spec create_custom_stack_run(map, User.t) :: custom_resp
  def create_custom_stack_run(attrs, %User{} = user) do
    %CustomStackRun{}
    |> CustomStackRun.changeset(attrs)
    |> allow(user, :write)
    |> when_ok(&Repo.insert_or_update/1)
  end

  @doc """
  Updates a custom stack run reference
  """
  @spec update_custom_stack_run(map, binary, User.t) :: custom_resp
  def update_custom_stack_run(attrs, id, %User{} = user) do
    Repo.get!(CustomStackRun, id)
    |> CustomStackRun.changeset(attrs)
    |> allow(user, :write)
    |> when_ok(:update)
  end

  @doc """
  Deletes a custom stack run entity
  """
  @spec delete_custom_stack_run(binary, User.t) :: custom_resp
  def delete_custom_stack_run(id, %User{} = user) do
    Repo.get!(CustomStackRun, id)
    |> allow(user, :write)
    |> when_ok(:delete)
  end

  defp notify_stack_status({:ok, %{run: run} = result}) do
    with %{stack: %Stack{} = stack} <- result,
      do: handle_notify(PubSub.StackStatusChanged, stack)
    {:ok, run}
  end
  defp notify_stack_status(err), do: err

  defp notify({:ok, %Stack{} = stack}, :create, actor),
    do: handle_notify(PubSub.StackCreated, stack, actor: actor)
  defp notify({:ok, %Stack{} = stack}, :update, actor),
    do: handle_notify(PubSub.StackUpdated, stack, actor: actor)
  defp notify({:ok, %Stack{} = stack}, :delete, actor),
    do: handle_notify(PubSub.StackDeleted, stack, actor: actor)
  defp notify({:ok, %Stack{} = stack}, :detach, actor),
    do: handle_notify(PubSub.StackDetached, stack, actor: actor)
  defp notify(pass, _, _), do: pass

  defp notify({:ok, %StackRun{} = stack}, :create),
    do: notify_after(:timer.seconds(5), PubSub.StackRunCreated, stack)
  defp notify({:ok, %RunLog{} = log}, :create),
    do: handle_notify(PubSub.RunLogsCreated, log)
  defp notify({:ok, %RunStep{} = step}, :update),
    do: handle_notify(PubSub.RunStepUpdated, step)
  defp notify({:ok, %StackRun{} = stack}, :update),
    do: handle_notify(PubSub.StackRunUpdated, stack)
  defp notify({:ok, %StackRun{} = stack}, :complete),
    do: handle_notify(PubSub.StackRunCompleted, stack)

  defp notify(pass, _), do: pass
end
