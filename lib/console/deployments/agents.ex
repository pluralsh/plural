defmodule Console.Deployments.Agents do
  use Console.Services.Base
  use Nebulex.Caching
  require Logger
  import Console.Deployments.Policies
  import Console.Deployments.Pr.Git, only: [backfill_token: 1, backfill_token_with_expiry: 1, to_http: 2]
  import Console.Schema.AgentRun, only: [is_terminal: 1]
  alias Console.Deployments.Pr.Review
  alias Console.Services.Users
  alias Console.Deployments.{Clusters, Pr.Dispatcher, Git, Workbenches, Attachments}
  alias Console.Devboxes.AgentRuns, as: DevboxRuns
  alias Console.Federation.Workload
  alias Console.AI.Tool
  alias Console.PubSub
  alias Console.Prom.Tokens
  alias Kazan.Apis.Core.V1, as: CoreV1
  alias Console.Schema.{
    AgentRuntime,
    AgentRun,
    AgentPrompt,
    AgentPromptHistory,
    Cluster,
    User,
    ScmConnection,
    PullRequest,
    AgentMessage,
    AgentRunRepository,
    WorkbenchJob,
    WorkbenchJobActivity,
    AgentRunUpload
  }
  require EEx

  @multilevel_adapter Console.conf(:multilevel_cache)

  @type error :: Console.error
  @type agent_run_resp :: {:ok, AgentRun.t} | error
  @type agent_run_upload_resp :: {:ok, AgentRunUpload.t} | error
  @type agent_runtime_resp :: {:ok, AgentRuntime.t} | error
  @type agent_msg_resp :: {:ok, AgentMessage.t} | error
  @type prompt_resp :: {:ok, AgentPromptHistory.t} | error

  def default_runtime(), do: Repo.get_by(AgentRuntime, default: true)

  def get_agent_runtime!(id), do: Repo.get!(AgentRuntime, id)

  def get_agent_runtime(cluster_id, name),
    do: Repo.get_by(AgentRuntime, cluster_id: cluster_id, name: name)

  def get_agent_runtime!(cluster_id, name),
    do: Repo.get_by!(AgentRuntime, cluster_id: cluster_id, name: name)

  def get_agent_run(id), do: Repo.get(AgentRun, id)
  def get_agent_run!(id), do: Repo.get!(AgentRun, id)

  @doc """
  Finds an agent runtime by name and cluster id (with the latter being optional)
  """
  @spec find_runtime(binary, binary) :: agent_runtime_resp
  def find_runtime(runtime, cid) when is_binary(runtime) and is_binary(cid) do
    case get_agent_runtime(cid, runtime) do
      %AgentRuntime{} = runtime -> {:ok, runtime}
      nil -> {:error, "could not find agent runtime #{runtime}"}
    end
  end

  def find_runtime(runtime, _) when is_binary(runtime) do
    AgentRuntime.for_name(runtime)
    |> AgentRuntime.limit(1)
    |> Repo.one()
    |> case do
      %AgentRuntime{} = runtime -> {:ok, runtime}
      nil -> {:error, "could not find agent runtime #{runtime}"}
    end
  end

  def find_runtime(_, _), do: {:error, "must at least specify runtime to generate an agent run"}

  @doc """
  Checks if an agent runtime exists for a cluster
  """
  @spec has_runtime?(Cluster.t) :: boolean
  def has_runtime?(%Cluster{id: cluster_id}) do
    AgentRuntime.for_cluster(cluster_id)
    |> Repo.exists?()
  end

  @doc """
  Upserts an agent runtime, can only be performed by deployment operators or admins
  """
  @spec upsert_agent_runtime(map, Cluster.t) :: agent_runtime_resp
  def upsert_agent_runtime(attrs, %Cluster{} = cluster),
    do: upsert_agent_runtime(attrs, cluster, cluster)

  @spec upsert_agent_runtime(map, Cluster.t | nil, User.t | Cluster.t | nil) :: agent_runtime_resp
  def upsert_agent_runtime(%{name: name} = attrs, %Cluster{id: cid}, actor) do
    runtime = get_agent_runtime(cid, name) |> Repo.preload([:create_bindings, :scm_connections])

    with {:ok, _} <- allow(runtime || %AgentRuntime{cluster_id: cid}, actor, :write),
         :ok <- Clusters.agents_allowed(cid),
         {:ok, attrs} <- resolve_scm_connection(attrs),
         {:ok, attrs} <- resolve_additional_scm_connections(attrs),
         {:ok, attrs} <- DevboxRuns.resolve_runtime(attrs, runtime, cid) do
      case runtime do
        %AgentRuntime{} = runtime -> runtime
        nil -> %AgentRuntime{cluster_id: cid, scm_connections: []}
      end
      |> AgentRuntime.changeset(stabilize(attrs, runtime || %AgentRuntime{create_bindings: []}))
      |> Repo.insert_or_update()
    end
  end
  def upsert_agent_runtime(_, nil, _), do: {:error, "cluster is required"}
  def upsert_agent_runtime(_, _, _), do: {:error, "name is required"}

  defp resolve_scm_connection(%{scm_connection: name} = attrs) when is_binary(name) do
    case Git.get_scm_connection_by_name(name) do
      %ScmConnection{id: id} ->
        attrs
        |> Map.put(:connection_id, id)
        |> Map.delete(:scm_connection)
        |> ok()
      nil ->
        {:error, "could not find scm connection #{name}"}
    end
  end

  defp resolve_scm_connection(attrs), do: {:ok, attrs}

  # The runtime's spec is the whole list: one that sends none (including an operator that predates the field, whose
  # runtimes can't have any) clears them.
  defp resolve_additional_scm_connections(attrs) do
    {names, attrs} = Map.pop(attrs, :additional_scm_connections)
    (names || [])
    |> Enum.filter(&is_binary/1)
    |> Enum.uniq()
    |> Enum.with_index()
    |> Enum.reduce_while([], fn {name, position}, acc ->
      case Git.get_scm_connection_by_name(name) do
        %ScmConnection{id: id} -> {:cont, [%{connection_id: id, position: position} | acc]}
        nil -> {:halt, {:error, "could not find scm connection #{name}"}}
      end
    end)
    |> case do
      {:error, _} = err -> err
      conns -> {:ok, Map.put(attrs, :scm_connections, Enum.reverse(conns))}
    end
  end

  defp stabilize(%{create_bindings: [_ | _] = bindings} = attrs, %AgentRuntime{create_bindings: old_bindings}) do
    Users.stabilize_bindings(bindings, old_bindings)
    |> update_map(:create_bindings, attrs)
  end
  defp stabilize(attrs, _), do: attrs

  @doc """
  Deletes an agent runtime, can only be performed by deployment operators
  """
  @spec delete_agent_runtime(binary, Cluster.t) :: agent_runtime_resp
  def delete_agent_runtime(id, %Cluster{id: cluster_id}) do
    case get_agent_runtime!(id) do
      %AgentRuntime{cluster_id: ^cluster_id} = runtime ->
        runtime
        |> AgentRuntime.changeset()
        |> Repo.delete()
      _ -> {:error, "clusters can only delete their own agent runtimes"}
    end
  end

  @doc """
  Creates an agent run, initiated by an ordinary user with create bindings against the runtime.  Runs spawned
  by a workbench can pass `attachments`, sandbox paths of existing workbench files the harness will download.
  """
  @spec create_agent_run(map, binary, User.t) :: agent_run_resp
  def create_agent_run(attrs, runtime_id, %User{id: user_id} = user) do
    start_transaction()
    |> add_operation(:runtime, fn _ ->
      get_agent_runtime!(runtime_id)
      |> Repo.preload([:create_bindings])
      |> allow(user, :create)
    end)
    |> add_operation(:run, fn %{runtime: runtime} ->
      with {:ok, instance_id, attrs} <- DevboxRuns.reserve(runtime, attrs, user) do
        %AgentRun{runtime_id: runtime_id, user_id: user_id, runner_type: runtime.runner_type, devbox_instance_id: instance_id}
        |> AgentRun.changeset(Map.put(attrs, :status, :pending))
        |> Repo.insert()
      end
    end)
    |> add_operation(:bound, fn %{run: run} -> DevboxRuns.bind_instance(run) end)
    |> add_operation(:activity, fn %{run: run} ->
      case attrs[:activity] do
        %WorkbenchJobActivity{} = activity ->
          Workbenches.associate_agent_run(activity, run.id)
        _ ->
          {:ok, run}
      end
    end)
    |> add_operation(:repo, fn %{run: %AgentRun{} = run, runtime: runtime} ->
      case AgentRuntime.allowed_repository?(runtime, run.repository) do
        true -> {:ok, run}
        false -> {:error, "repository is not allowed for this runtime, allowed repositories: #{inspect(runtime.allowed_repositories || [])}"}
      end
    end)
    |> add_operation(:attachments, fn %{run: run} ->
      run_attachments(run, %{agent_run_id: run.id}, &Attachments.link(attrs[:attachments], &1, &2), attrs[:attachments])
    end)
    |> execute(extract: :run)
    |> case do
      {:ok, %AgentRun{devbox_instance_id: id}} = ok when is_binary(id) ->
        Console.Devboxes.notify({:ok, Console.Devboxes.get_instance!(id)}, :create)
        ok
      result -> result
    end
    |> notify(:create)
  end

  @doc """
  Shares or unshares an agent run, can only be performed by the user who initiated it
  """
  @spec share_agent_run(binary, boolean, User.t) :: agent_run_resp
  def share_agent_run(run_id, shared, %User{} = user) when is_boolean(shared) do
    get_agent_run!(run_id)
    |> AgentRun.changeset(%{shared: shared})
    |> allow(user, :share)
    |> when_ok(:update)
  end

  @doc """
  Updates an agent run, can only be performed by deployment operators
  """
  @spec update_agent_run(map, binary, Cluster.t) :: agent_run_resp
  def update_agent_run(attrs, run_id, %Cluster{} = cluster) do
    start_transaction()
    |> add_operation(:run, fn _ -> validate_run(run_id, cluster) end)
    |> add_operation(:devbox, fn
      %{run: %AgentRun{runner_type: :devbox, status: prior} = run} when not is_terminal(prior) and attrs.status in [:failed, :cancelled] ->
        DevboxRuns.stop_instance(run, attrs[:error] || "agent run #{attrs.status}")
      _ -> {:ok, nil}
    end)
    |> add_operation(:update, fn %{run: run} ->
      case run do
        %AgentRun{runner_type: :devbox, status: status} when is_terminal(status) -> {:ok, run}
        %AgentRun{runner_type: :devbox} ->
          attrs = Map.drop(attrs, ~w(usage repository branch head_branch followup_pr_url approval approved_at)a)
          update_devbox_run(run, attrs)
        _ -> AgentRun.changeset(run, attrs) |> Repo.update()
      end
    end)
    |> execute()
    |> case do
      {:ok, %{run: %AgentRun{runner_type: :devbox}, devbox: inst, update: run}} ->
        Console.Devboxes.notify({:ok, inst}, :end)
        {:ok, run}
      {:ok, %{run: prior, update: run}} ->
        Tokens.record_delta(run.usage, prior.usage, %{source: "agent_run", agent: prior.runtime.type})
        {:ok, run}
      err -> err
    end
    |> notify(:update)
  end

  # The composer may commit a prompt between the harness's last queue poll and this update.
  # A pending run with an exited harness pod is scheduled again with the same devbox and turn IDs.
  defp update_devbox_run(run, %{status: :successful} = attrs) do
    attrs = case Repo.exists?(AgentPrompt.for_run(run.id) |> AgentPrompt.without_finished_turn()) do
      true -> Map.merge(attrs, %{status: :pending, pod_reference: nil})
      false -> attrs
    end
    AgentRun.changeset(run, attrs) |> Repo.update()
  end
  defp update_devbox_run(run, attrs), do: AgentRun.changeset(run, attrs) |> Repo.update()

  def message_output(%{message_id: message_id} = attrs, %Cluster{id: cluster_id} = cluster) do
    with %AgentMessage{agent_run: %{runtime: %{cluster_id: ^cluster_id}} = run} <-
           cached_agent_message(message_id),
         true <- Workload.bound?(cluster, run.id) do
      attrs
      |> Map.put(:agent_run_id, run.id)
      |> AgentMessage.Stdout.new(cluster)
      |> then(&notify({:ok, &1}, :create))
    else
      _ -> {:error, "clusters can only update their own agent runs"}
    end
  end

  @decorate cacheable(
              cache: @multilevel_adapter,
              key: {:agent_message_for_output, message_id},
              opts: [ttl: :timer.hours(1)]
            )
  defp cached_agent_message(message_id),
    do: Repo.get(AgentMessage, message_id) |> Repo.preload(agent_run: :runtime)

  @doc """
  Creates a new upload bundle for an agent run, can only be performed by the cluster it runs on.
  """
  @spec agent_run_uploads(map, binary, Cluster.t) :: agent_run_upload_resp
  def agent_run_uploads(attrs, run_id, %Cluster{} = cluster) do
    start_transaction()
    |> add_operation(:upload, fn _ ->
      case Console.conf(:object_store) do
        true -> {:ok, true}
        _ -> {:error, "object store is not enabled for this instance, uploads will fail"}
      end
    end)
    |> add_operation(:run, fn _ -> validate_run(run_id, cluster) end)
    |> add_operation(:upload_record, fn %{run: run} ->
      case AgentRunUpload.for_run(run.id) |> AgentRunUpload.with_limit(1) |> Repo.one() do
        %AgentRunUpload{} = upload -> {:ok, upload}
        nil -> Repo.insert(%AgentRunUpload{agent_run_id: run.id})
      end
    end)
    |> add_operation(:create, fn %{upload_record: upload} ->
      # GraphQL always sends session/screenRecording/patch variables; nil means
      # "not provided this call". Drop those keys so Waffle does not clear prior
      # artifacts (e.g. a follow-up session-only upload wiping the PR patch).
      upload_attrs = drop_nil_upload_attrs(attrs)
      changeset = AgentRunUpload.changeset(upload, upload_attrs)

      case Repo.update(changeset) do
        {:ok, upload} -> {:ok, upload}
        {:error, changeset} = error ->
          Logger.error("failed to create agent run upload",
            agent_run_id: run_id,
            upload_id: upload.id,
            attrs: inspect_upload_attrs(upload_attrs),
            errors: inspect(changeset.errors)
          )

          error
      end
    end)
    |> execute(extract: :create)
    |> notify(:create)
  end

  @upload_fields ~w(session screen_recording patch)a
  @upload_field_strings ~w(session screen_recording patch)

  defp drop_nil_upload_attrs(attrs) when is_map(attrs) do
    Map.reject(attrs, fn
      {key, nil} when key in @upload_fields -> true
      {key, nil} when key in @upload_field_strings -> true
      _ -> false
    end)
  end
  defp drop_nil_upload_attrs(attrs), do: attrs

  defp inspect_upload_attrs(attrs) do
    attrs
    |> Enum.map(fn
      {field, %Plug.Upload{} = upload} ->
        {field, %{filename: upload.filename, content_type: upload.content_type, path: upload.path}}

      {field, value} ->
        {field, value}
    end)
    |> Enum.into(%{})
    |> inspect()
  end

  @spec create_agent_message(map, binary, Cluster.t) :: agent_msg_resp
  def create_agent_message(attrs, run_id, %Cluster{} = cluster) do
    with :ok <- validate_run_owner(run_id, cluster) do
      %AgentMessage{agent_run_id: run_id}
      |> AgentMessage.changeset(attrs)
      |> Repo.insert()
      |> notify(:create)
    end
  end

  @spec update_agent_message(map, binary, Cluster.t) :: agent_msg_resp
  def update_agent_message(attrs, message_id, %Cluster{} = cluster) do
    message = Repo.get!(AgentMessage, message_id)
    with :ok <- validate_run_owner(message.agent_run_id, cluster) do
      message
      |> AgentMessage.changeset(attrs)
      |> Repo.update()
      |> notify(:update)
    end
  end

  defp validate_run_owner(run_id, %Cluster{id: cluster_id} = cluster) do
    with ^cluster_id <- agent_run_cluster_id(run_id),
         true <- Workload.bound?(cluster, run_id) do
      :ok
    else
      _ -> {:error, "clusters can only update their own agent runs"}
    end
  end

  # a run's runtime, and so its cluster, never changes, so this is safe to cache for the life of the run
  @decorate cacheable(
              cache: @multilevel_adapter,
              key: {:agent_run_cluster, run_id},
              opts: [ttl: :timer.hours(1)]
            )
  defp agent_run_cluster_id(run_id),
    do: Repo.one(AgentRun.cluster_id(run_id))

  defp validate_run(run_id, %Cluster{id: cluster_id} = cluster, preloads \\ [:runtime]) do
    AgentRun.with_lock()
    |> Repo.get!(run_id)
    |> Repo.preload(preloads)
    |> case do
      %AgentRun{id: id, runtime: %AgentRuntime{cluster_id: ^cluster_id}} = run ->
        case Workload.bound?(cluster, id) do
          true -> {:ok, run}
          false -> {:error, "clusters can only update their own agent runs"}
        end
      _ -> {:error, "clusters can only update their own agent runs"}
    end
  end

  @doc """
  Cancels an agent run, can only be performed by the user who initiated it
  """
  @spec cancel_agent_run(binary, User.t) :: agent_run_resp
  def cancel_agent_run(run_id, %User{id: user_id} = user) do
    start_transaction()
    |> add_operation(:run, fn _ ->
      case Repo.get!(AgentRun.with_lock(), run_id) do
        %AgentRun{runner_type: :devbox, user_id: ^user_id, status: status} when is_terminal(status) -> {:error, "agent run has already ended"}
        %AgentRun{user_id: ^user_id} = run -> {:ok, run}
        _ -> {:error, "users can only cancel their own agent runs"}
      end
    end)
    |> add_operation(:devbox, fn %{run: run} -> DevboxRuns.stop_instance(run, "cancelled by #{user.email}") end)
    |> add_operation(:update, fn %{run: run} ->
      AgentRun.changeset(run, %{status: :cancelled})
      |> Repo.update()
    end)
    |> execute()
    |> case do
      {:ok, %{devbox: inst, update: run}} ->
        Console.Devboxes.notify({:ok, inst}, :end)
        {:ok, run}
      err -> err
    end
    |> notify(:update)
  end

  @doc """
  Approves an agent run that is paused pending user approval.
  """
  @spec approve_agent_run(binary, User.t) :: agent_run_resp
  def approve_agent_run(run_id, %User{} = user) do
    start_transaction()
    |> add_operation(:run, fn _ ->
      Repo.get!(AgentRun.with_lock(), run_id)
      |> allow(user, :update)
    end)
    |> add_operation(:update, fn
      %{run: %AgentRun{approval: false}} ->
        {:error, "agent run does not require approval"}

      %{run: %AgentRun{status: :pending_approval, approved_at: nil} = run} ->
        AgentRun.changeset(run, %{approved_at: Timex.now()})
        |> Repo.update()

      %{run: %AgentRun{status: :pending_approval} = run} ->
        {:ok, run}

      %{run: %AgentRun{}} ->
        {:error, "agent run is not pending approval"}
    end)
    |> execute(extract: :update)
    |> notify(:update)
  end

  @doc """
  Creates a new prompt for this agent run.

  For terminal runs, requeues the run to pending with followup enabled so the
  harness can restore the uploaded session and continue from prior history.
  """
  @spec create_prompt(binary, binary, User.t, [Plug.Upload.t], [binary]) :: prompt_resp
  def create_prompt(prompt, run_id, %User{} = user, attachments \\ [], files \\ []) do
    start_transaction()
    |> add_operation(:run, fn _ ->
      run =
        AgentRun.with_lock()
        |> Repo.get!(run_id)
        |> Repo.preload([:upload])

      with {:ok, run} <- allow(run, user, :update) do
        validate_terminal_reprompt(run)
      end
    end)
    |> add_operation(:requeue, fn %{run: run} -> requeue_terminal_run(run) end)
    |> add_operation(:prompt, fn _ ->
      %AgentPromptHistory{}
      |> AgentPromptHistory.changeset(%{prompt: prompt, agent_run_id: run_id})
      |> Repo.insert()
    end)
    |> add_operation(:agent_prompt, fn _ ->
      %AgentPrompt{}
      |> AgentPrompt.changeset(%{prompt: prompt, agent_run_id: run_id})
      |> Repo.insert()
    end)
    |> add_operation(:message, fn _ ->
      %AgentMessage{}
      |> AgentMessage.changeset(%{role: :user, message: prompt, agent_run_id: run_id})
      |> Repo.insert()
    end)
    |> add_operation(:attachments, fn %{run: run, agent_prompt: agent_prompt} ->
      assocs = %{agent_prompt_id: agent_prompt.id, agent_run_id: run.id}
      run_attachments(run, assocs, &Attachments.create(attachments, &1, &2), attachments)
    end)
    |> add_operation(:files, fn %{run: run, agent_prompt: agent_prompt} ->
      assocs = %{agent_prompt_id: agent_prompt.id, agent_run_id: run.id}
      run_attachments(run, assocs, &Attachments.link(files, &1, &2), files)
    end)
    |> execute()
    |> case do
      {:ok, %{prompt: history, requeue: {:requeued, run}}} ->
        notify({:ok, run}, :update)
        {:ok, history}
      {:ok, %{prompt: history, agent_prompt: prompt}} ->
        handle_notify(PubSub.AgentPromptCreated, prompt)
        {:ok, history}
      err -> err
    end
  end

  defp validate_terminal_reprompt(%AgentRun{status: status, mode: :review}) when is_terminal(status),
    do: {:error, "review mode agent runs cannot be reprompted"}
  defp validate_terminal_reprompt(%AgentRun{runner_type: :devbox, status: status} = run) when is_terminal(status),
    do: DevboxRuns.resumable(run)
  defp validate_terminal_reprompt(%AgentRun{status: status} = run) when is_terminal(status) do
    cond do
      Console.conf(:object_store) != true ->
        {:error, "object store is not enabled for this instance, agent run reprompting requires session uploads"}
      !has_session_upload?(run) ->
        {:error, "agent run has no uploaded session to restore"}
      true ->
        {:ok, run}
    end
  end
  defp validate_terminal_reprompt(%AgentRun{} = run), do: {:ok, run}

  defp has_session_upload?(%AgentRun{upload: %AgentRunUpload{session: session}})
       when is_binary(session) and byte_size(session) > 0,
    do: true
  defp has_session_upload?(%AgentRun{upload: %AgentRunUpload{session: %{file_name: name}}})
       when is_binary(name) and byte_size(name) > 0,
    do: true
  defp has_session_upload?(_), do: false

  # Keep AgentRun.prompt as the original task. The follow-up text is stored on
  # AgentPrompt and claimed by the harness at boot via applyFollowupBootPrompt.
  defp requeue_terminal_run(%AgentRun{status: status, id: run_id} = run) when is_terminal(status) do
    AgentPrompt.for_run(run_id)
    |> Repo.delete_all()

    run
    |> AgentRun.changeset(%{
      status: :pending,
      followup: true,
      error: nil,
      pod_reference: nil,
      approved_at: nil
    })
    |> Repo.update()
    |> case do
      {:ok, updated} -> {:ok, {:requeued, updated}}
      err -> err
    end
  end
  defp requeue_terminal_run(%AgentRun{} = run), do: {:ok, {:noop, run}}

  # attachments live in a workbench's filesystem, so only runs spawned by a workbench can have them
  defp run_attachments(_, _, _, empty) when empty in [nil, []], do: {:ok, []}
  defp run_attachments(run, assocs, fun, _) do
    case Repo.preload(run, :workbench_job, force: true) do
      %AgentRun{workbench_job: %WorkbenchJob{workbench_id: wid}} -> fun.(wid, assocs)
      _ -> {:error, "file attachments are only supported for agent runs spawned by a workbench"}
    end
  end

  @doc """
  Creates a pull request for an agent run, can only be performed by the user who initiated it
  """
  @spec agent_pull_request(map, binary, User.t) :: Git.pr_resp
  def agent_pull_request(%{title: _, body: _, base: _, head: _} = attrs, run_id, %User{} = user) do
    create_run_pr(get_agent_run!(run_id), attrs, user)
  end

  defp create_run_pr(%AgentRun{runner_type: :devbox} = run, attrs, user) do
    with {:ok, _} <- allow(run, user, :pr),
         %{devbox_instance: %{} = instance, devbox_instance_session: %{id: _} = thread} <-
           Repo.preload(run, [:devbox_instance, :devbox_instance_session]) do
      pr = Map.merge(attrs, %{repository: run.repository, base_branch: attrs.base, head_branch: attrs.head})
      Console.Devboxes.Ingest.create_devbox_pr(instance, thread, pr, %{source: :mcp})
    else
      %AgentRun{} -> {:error, "the agent run has no bound devbox thread"}
      err -> err
    end
  end
  defp create_run_pr(run, %{title: t, body: b, base: ba, head: he} = attrs, user) do
    run = Repo.preload(run, [runtime: :connection, workbench_job_activity_agent_run: [workbench_job_activity: :workbench_job]])
    shas = Map.new(attrs[:commit_shas] || [], & {&1[:branch], &1[:sha]})
    with {:ok, run} <- allow(run, user, :pr),
         %ScmConnection{} = conn <- scm_connection(run),
         {:ok, conn} <- backfill_token(conn),
         conn = %{conn | commit_shas: shas},
         {:ok, run} <- persist_pr_branches(run, ba, he),
         {:ok, run} <- ensure_pr_approved(run),
         {:ok, pr_info} <- Dispatcher.pr(conn, t, b, repository_url(run), ba, he) do
      %PullRequest{fresh: true}
      |> PullRequest.changeset(
        Map.merge(pr_info, Map.take(run, ~w(flow_id session_id)a))
        |> Map.put(:agent_run_id, run.id)
        |> Map.merge(workbench_pr_attrs(run))
        |> Map.put(:difficulty, attrs[:difficulty])
      )
      |> Repo.insert()
      |> notify(:create)
    else
      nil -> {:error, "no scm connection found"}
      err -> err
    end
  end

  @doc """
  Publishes a normalized agent review to the pull request's SCM provider.

  The summary comment is updated on subsequent calls while inline comments are
  always created as new comments.
  """
  @spec agent_pr_review(Review.t(), binary, User.t()) :: {:ok, PullRequest.t()} | Console.error
  def agent_pr_review(%Review{url: url} = review, run_id, %User{} = user) do
    run =
      get_agent_run!(run_id)
      |> Repo.preload([runtime: :connection])

    with {:ok, %AgentRun{mode: :review} = run} <- allow(run, user, :update),
         :ok <- review_target(run, url),
         %ScmConnection{} = conn <- scm_connection(run),
         {:ok, conn} <- backfill_token(conn),
         {:ok, %PullRequest{} = pr} <- find_pull_request(conn, url),
         {:ok, comment_id} <-
           Dispatcher.agent_review(conn, %{pr | comment_id: pr.review_comment_id}, review) do
      pr
      |> PullRequest.changeset(%{review_comment_id: comment_id})
      |> Repo.insert_or_update()
    else
      {:ok, %AgentRun{}} -> {:error, "agent run must be in review mode"}
      nil -> {:error, "no scm connection found"}
      err -> err
    end
  end

  defp review_target(%AgentRun{runner_type: :devbox, followup_pr_url: url, status: :running}, url), do: :ok
  defp review_target(%AgentRun{runner_type: :devbox}, _), do: {:error, "review must target the active agent run's pull request"}
  defp review_target(_, _), do: :ok

  @doc """
  Creates or updates the SCM check associated with a review-mode agent run.
  """
  @spec agent_review_check(AgentRun.t()) :: {:ok, AgentRun.t()} | Console.error
  def agent_review_check(
        %AgentRun{id: id, mode: :review, followup_pr_url: url}
      )
      when is_binary(url) do
    start_transaction()
    |> add_operation(:run, fn _ ->
      get_agent_run!(id)
      |> Repo.preload([runtime: :connection])
      |> ok()
    end)
    |> add_operation(:check, fn %{run: run} ->
      with {:connection, %ScmConnection{} = conn} <- {:connection, scm_connection(run)},
           {:ok, conn} <- backfill_token(conn),
           {:ok, %PullRequest{} = pr} <- find_check_pull_request(conn, url),
           {:sha, sha} when is_binary(sha) <- {:sha, pr.commit_sha || pr.sha} do
        Dispatcher.commit_status(conn, pr, run.check_id, check_status(run), %{
          sha: sha,
          url: Console.url("/ai/agent-runs/#{run.id}"),
          name: "Plural: Agent review",
          description: "Plural agent review",
          summary: String.trim(review_check_blob(run: run))
        })
        |> persist_check(run)
      else
        {:connection, _} -> {:error, "no scm connection found"}
        {:sha, _} -> {:error, "could not find pull request head commit"}
        error -> error
      end
    end)
    |> execute(extract: :check)
  end
  def agent_review_check(%AgentRun{} = run), do: {:ok, run}

  defp persist_check({:ok, id}, %AgentRun{} = run) when is_binary(id) do
    run
    |> AgentRun.changeset(%{check_id: id})
    |> Repo.update()
  end
  defp persist_check(:ok, %AgentRun{} = run), do: {:ok, run}
  defp persist_check(error, _), do: error

  defp check_status(%AgentRun{status: status}) when is_terminal(status), do: status
  defp check_status(%AgentRun{}), do: :running

  defp find_pull_request(conn, url) do
    case Repo.get_by(PullRequest, url: url) do
      %PullRequest{} = pr -> {:ok, pr}
      nil -> external_pr(conn, url)
    end
  end

  defp find_check_pull_request(conn, url) do
    with {:ok, %PullRequest{commit_sha: s1, sha: s2} = pr}
            when not is_binary(s1) and not is_binary(s2) <- find_pull_request(conn, url),
         {:ok, external} <- external_pr(conn, url) do
      {:ok, %{pr | commit_sha: external.commit_sha, sha: external.sha}}
    end
  end

  defp external_pr(conn, url) do
    with {:ok, attrs} <- Dispatcher.pr_details(conn, url) do
      attrs
      |> Map.take(~w(title body commit_sha sha ref base)a)
      |> Map.put(:url, url)
      |> then(& {:ok, struct(PullRequest, &1)})
    end
  end

  def ensure_pr_approved(%AgentRun{runner_type: :devbox, id: id}) do
    result = Repo.transact(fn ->
      case Repo.get!(AgentRun.with_lock(), id) do
        %AgentRun{status: status} when status not in [:running, :babysitting, :pending_approval] ->
          {:error, "agent run is no longer active"}
        %AgentRun{approval: true, approved_at: nil, status: :pending_approval} ->
          {:ok, :awaiting_approval}
        %AgentRun{approval: true, approved_at: nil} = run ->
          with {:ok, updated} <- run |> AgentRun.changeset(%{status: :pending_approval}) |> Repo.update(),
            do: {:ok, {:awaiting_approval, updated}}
        run -> {:ok, run}
      end
    end)

    case result do
      {:ok, {:awaiting_approval, updated}} ->
        notify({:ok, updated}, :update)
        {:error, "agent run must be approved before creating a pull request"}
      {:ok, :awaiting_approval} -> {:error, "agent run must be approved before creating a pull request"}
      other -> other
    end
  end
  def ensure_pr_approved(%AgentRun{approval: true, approved_at: nil} = run) do
    case AgentRun.changeset(run, %{status: :pending_approval})
         |> Repo.update()
         |> notify(:update) do
      {:ok, _} -> {:error, "agent run must be approved before creating a pull request"}
      err -> err
    end
  end
  def ensure_pr_approved(%AgentRun{} = run), do: {:ok, run}

  def persist_pr_branches(%AgentRun{} = run, base, head) when is_binary(head) do
    Console.drop_nils(%{
      head_branch: head,
      branch: base
    })
    |> then(&AgentRun.changeset(run, &1))
    |> Repo.update()
    |> notify(:update)
  end
  def persist_pr_branches(%AgentRun{} = run, _, _), do: {:ok, run}

  @doc """
  Updates the todos for an agent run, can only be performed by the user who initiated it
  """
  @spec update_todos([map], binary, User.t) :: agent_run_resp
  def update_todos(todos, run_id, %User{} = user) do
    start_transaction()
    |> add_operation(:run, fn _ ->
      get_agent_run!(run_id)
      |> allow(user, :update)
    end)
    |> add_operation(:update, fn %{run: run} ->
      AgentRun.changeset(run, %{todos: todos})
      |> Repo.update()
    end)
    |> execute(extract: :update)
    |> notify(:update)
  end

  @doc """
  Updates the analysis for an agent run, can only be performed by the user who initiated it
  """
  @spec update_analysis(map, binary, User.t) :: agent_run_resp
  def update_analysis(analysis, run_id, %User{} = user) do
    start_transaction()
    |> add_operation(:run, fn _ ->
      get_agent_run!(run_id)
      |> allow(user, :update)
    end)
    |> add_operation(:update, fn %{run: run} ->
      AgentRun.changeset(run, %{analysis: analysis})
      |> Repo.update()
    end)
    |> execute(extract: :update)
    |> notify(:update)
  end

  @doc """
  It will record the repository for an agent run if it was successful
  """
  @spec record_repository(AgentRun.t) :: {:ok, AgentRunRepository.t} | error
  def record_repository(%AgentRun{repository: repo, status: :successful}) do
    case Repo.get_by(AgentRunRepository, url: repo) do
      %AgentRunRepository{} = repo -> repo
      _ -> %AgentRunRepository{url: repo}
    end
    |> AgentRunRepository.changeset(%{last_used_at: Timex.now(), url: repo})
    |> Repo.insert_or_update()
  end
  def record_repository(_), do: {:error, "cannot record repository for non-successful agent runs"}

  @doc """
  Fetches the k8s pod resource from the agent run configured cluster via KAS
  """
  @spec run_pod(AgentRun.t) :: {:ok, CoreV1.Pod.t} | error
  def run_pod(%AgentRun{pod_reference: %{namespace: ns, name: name}} = run)
      when is_binary(ns) and is_binary(name) do
    %{runtime: %{cluster: cluster}} = Repo.preload(run, [runtime: :cluster])
    Clusters.control_plane(cluster)
    |> Kube.Utils.save_kubeconfig()

    CoreV1.read_namespaced_pod!(ns, name)
    |> Kube.Utils.run()
  end
  def run_pod(_), do: {:ok, nil}

  @doc """
  Fetches plural creds acting as the run's user, only for the cluster executing it.  Not even that user can have them:
  the jwt isn't marked as a session, so it would get theirs around sudo mode, see `Console.Sudo.session_required?/1`.
  """
  @spec plural_creds(AgentRun.t, Cluster.t) :: {:ok, %{token: binary, url: binary}} | error
  def plural_creds(%AgentRun{} = run, %Cluster{} = cluster) do
    run = Repo.preload(run, [:user])
    with {:ok, %AgentRun{user: %User{} = user}} <- allow(run, cluster, :creds),
         {:ok, token, _} <- Console.Guardian.encode_and_sign(user, %{}, ttl: {4, :hour}),
      do: {:ok, %{token: token, url: Console.graphql_endpoint()}}
  end

  # scoped to the run, so it only reaches the run's workbench, and only while the run is live
  # (see `ConsoleWeb.Plugs.WorkbenchMCP`)
  def workbench_mcp_url(%AgentRun{id: run_id} = run) do
    case Repo.preload(run, workbench_job: :workbench) do
      %{workbench_job: %{workbench: %{id: id}}} when is_binary(id) ->
        {:ok, Console.Deployments.Services.api_url("mcp/workbench/agent-runs/#{run_id}")}
      _ ->
        {:ok, nil}
    end
  end

  @doc """
  Resolves the SCM connection for an agent runtime or run, preferring the runtime's
  bound connection before falling back to deployment settings / default.

  A run picks the first connection serving its repository: the runtime's own (or the default) first, so it always
  wins when it works, then the runtime's additional connections in order.  When none of them serve it, it gets the
  runtime's own, as it always has.
  """
  @spec scm_connection(AgentRuntime.t() | AgentRun.t() | nil) :: ScmConnection.t() | nil
  def scm_connection(%AgentRun{runner_type: :devbox, repository: repo} = run) do
    case Repo.preload(run, :devbox_instance) do
      %{devbox_instance: %Console.Schema.DevboxInstance{} = inst} -> Console.Devboxes.Credentials.scm_connection(inst, repo)
      _ -> nil
    end
  end
  def scm_connection(%AgentRun{repository: repo} = run) do
    %AgentRun{runtime: runtime} = Repo.preload(run, [runtime: [:connection, scm_connections: :connection]])
    base = scm_connection(runtime)
    additional = additional_scm_connections(runtime)
    Enum.find([base | additional], base, &(match?(%ScmConnection{}, &1) and serves?(&1, repo)))
  end
  def scm_connection(%AgentRuntime{connection: %ScmConnection{} = conn}), do: conn
  def scm_connection(%AgentRuntime{connection_id: id}) when is_binary(id) do
    case Git.get_scm_connection(id) do
      %ScmConnection{} = conn -> conn
      _ -> Tool.scm_connection()
    end
  end
  def scm_connection(%AgentRuntime{}), do: Tool.scm_connection()
  def scm_connection(nil), do: Tool.scm_connection()

  defp additional_scm_connections(%AgentRuntime{scm_connections: [_ | _] = conns}),
    do: Enum.map(conns, & &1.connection)
  defp additional_scm_connections(_), do: []

  defp serves?(%ScmConnection{} = conn, repo) when is_binary(repo), do: Console.Deployments.Pr.Git.serves?(conn, repo)
  defp serves?(_, _), do: false

  def scm_creds(%AgentRun{} = run, actor) do
    with {:ok, _} <- allow(run, actor, :creds),
         :ok <- runtime_agents_allowed(run, actor),
         %ScmConnection{username: username, type: provider} = conn <- scm_connection(run),
         {:ok, conn, expires_at} <- backfill_token_with_expiry(conn) do
      ok(%{
        type: provider,
        base_url: conn.base_url,
        username: username || "apikey",
        token: conn.token,
        expires_at: expires_at,
        proxy: conn.proxy
      })
    else
      nil -> {:error, "no scm connection found"}
      err -> err
    end
  end

  defp runtime_agents_allowed(%AgentRun{} = run, %Cluster{}) do
    case Repo.preload(run, [:runtime]) do
      %AgentRun{runtime: %AgentRuntime{cluster_id: cid}} -> Clusters.agents_allowed(cid)
      _ -> {:error, Clusters.agents_disabled_error()}
    end
  end
  defp runtime_agents_allowed(_, _), do: :ok

  @doc """
  Converts the repository URL to a http URL
  """
  @spec repository_url(AgentRun.t()) :: binary
  def repository_url(%AgentRun{} = run) do
    case scm_connection(run) do
      %ScmConnection{} = conn -> to_http(conn, run.repository)
      _ -> run.repository
    end
  end

  @doc """
  Creates a review for a given pull request explaining the ai's thought process for a given agent run pr.
  """
  @spec pr_review(PullRequest.t()) :: {:ok, binary} | Console.error
  def pr_review(%PullRequest{agent_run_id: run_id} = pr) when is_binary(run_id) do
    run = get_agent_run!(run_id) |> Repo.preload([runtime: :connection])
    with %ScmConnection{} = conn <- scm_connection(run),
         {:ok, conn} <- backfill_token(conn) do
      Dispatcher.review(conn, pr, String.trim(pr_blob(pr: pr, run: run)))
    end
  end
  def pr_review(_), do: {:error, "no agent run id found"}

  @doc """
  Sanitizes a prompt by truncating it to 500 characters and returning the first line
  """
  @spec sanitize_prompt(binary) :: binary
  def sanitize_prompt(prompt) do
    case String.split(prompt, ~r/\n/) do
      [first | _] -> "#{String.trim_trailing(Console.truncate(first, 500), "...")}..."
      _ -> Console.truncate(prompt, 500)
    end
  end

  defp workbench_pr_attrs(%AgentRun{
    workbench_job_activity_agent_run: %{
      workbench_job_activity: %{workbench_job_id: job_id, workbench_job: %{workbench_id: workbench_id}}
    }
  }), do: %{workbench_job_id: job_id, workbench_id: workbench_id}
  defp workbench_pr_attrs(_), do: %{}

  EEx.function_from_file(:defp, :pr_blob, Path.join([:code.priv_dir(:console), "pr", "agent_review.md.eex"]), [:assigns])
  EEx.function_from_file(:defp, :review_check_blob, Path.join([:code.priv_dir(:console), "pr", "agent_review_check.md.eex"]), [:assigns])

  defp notify({:ok, %AgentRun{} = run}, :create),
    do: handle_notify(PubSub.AgentRunCreated, run)
  defp notify({:ok, %PullRequest{} = pr}, :create),
    do: handle_notify(PubSub.PullRequestCreated, pr)
  defp notify({:ok, %AgentRun{} = run}, :update),
    do: handle_notify(PubSub.AgentRunUpdated, run)
  defp notify({:ok, %AgentMessage{} = msg}, :create),
    do: handle_notify(PubSub.AgentMessageCreated, msg)
  defp notify({:ok, %AgentMessage{} = msg}, :update),
    do: handle_notify(PubSub.AgentMessageUpdated, msg)
  defp notify({:ok, %AgentMessage.Stdout{} = stdout}, :create),
    do: handle_notify(PubSub.AgentMessageStdoutCreated, stdout)
  defp notify(pass, _), do: pass
end
