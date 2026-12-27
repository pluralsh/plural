defmodule Console.Deployments.Workbenches do
  use Console.Services.Base
  use Nebulex.Caching
  import Console.Deployments.Policies
  import Console.AI.Workbench.Mentions
  import Console.Schema.WorkbenchJobActivity, only: [is_action: 1]
  alias Console.AI.Workbench.Toolchain
  alias Console.Deployments.Attachments
  alias Console.Schema.{
    User,
    Workbench,
    Workbench.Budget,
    AIUsage,
    WorkbenchJob,
    WorkbenchTool,
    WorkbenchJobActivity,
    WorkbenchJobResult,
    WorkbenchCron,
    WorkbenchPrompt,
    WorkbenchSkill,
    WorkbenchKnowledge,
    WorkbenchEval,
    WorkbenchEvalResult,
    WorkbenchWebhook,
    ObservabilityWebhook,
    IssueWebhook,
    ChatConnection,
    WorkbenchChatbot,
    WorkbenchPolicy,
    WorkbenchDevbox,
    WorkbenchJobActivityAgentRun,
    WorkbenchJobThought,
    AgentRun,
    Monitor,
    PullRequest,
    FlowWorkbench,
    StackRun,
    Service,
    QueuedPrompt
  }
  alias Console.AI.Provider
  alias Console.AI.Tools.Workbench.{FunctionCall, KubeDrain, KubeRequest, SavedPrompt, KubeShell}
  alias Console.Services.Users
  alias Console.Deployments.Settings
  alias Console.PubSub
  alias Kube.Utils, as: KUtils

  require EEx

  @type error :: Console.error
  @type workbench_resp :: {:ok, Workbench.t()} | error
  @type tool_resp :: {:ok, WorkbenchTool.t()} | error
  @type job_resp :: {:ok, WorkbenchJob.t()} | error
  @type activity_resp :: {:ok, WorkbenchJobActivity.t()} | error
  @type cron_resp :: {:ok, WorkbenchCron.t()} | error
  @type prompt_resp :: {:ok, WorkbenchPrompt.t()} | error
  @type queued_prompt_resp :: {:ok, QueuedPrompt.t()} | error
  @type skill_resp :: {:ok, WorkbenchSkill.t()} | error
  @type knowledge_resp :: {:ok, WorkbenchKnowledge.t()} | error
  @type eval_resp :: {:ok, WorkbenchEval.t()} | error
  @type webhook_resp :: {:ok, WorkbenchWebhook.t()} | error
  @type chatbot_resp :: {:ok, WorkbenchChatbot.t()} | error
  @type workbench_policy_resp :: {:ok, WorkbenchPolicy.t()} | error

  @cache_adapter Console.conf(:cache_adapter)
  @ttl :timer.hours(6)
  @max_knowledge 10

  def get_workbench!(id), do: Repo.get!(Workbench, id)
  def get_workbench_with_lock!(id), do: Repo.get!(Workbench.with_lock(), id)
  def get_workbench(id), do: Repo.get(Workbench, id)
  def get_workbench_job!(id), do: Repo.get!(WorkbenchJob, id)
  def get_workbench_job(id), do: Repo.get(WorkbenchJob, id)

  def get_workbench_job_activity!(id), do: Repo.get!(WorkbenchJobActivity, id)
  def get_workbench_job_activity(id), do: Repo.get(WorkbenchJobActivity, id)

  def get_workbench_by_name(name), do: Repo.get_by(Workbench, name: name)
  def get_workbench_by_name!(name), do: Repo.get_by!(Workbench, name: name)

  def get_workbench_tool!(id), do: Repo.get!(WorkbenchTool, id)
  def get_workbench_tool(id), do: Repo.get(WorkbenchTool, id)

  def get_workbench_tool_by_name(name), do: Repo.get_by(WorkbenchTool, name: name)
  def get_workbench_tool_by_name!(name), do: Repo.get_by!(WorkbenchTool, name: name)

  def get_workbench_cron!(id), do: Repo.get!(WorkbenchCron, id)
  def get_workbench_cron(id), do: Repo.get(WorkbenchCron, id)
  def get_workbench_prompt!(id), do: Repo.get!(WorkbenchPrompt, id)
  def get_workbench_prompt(id), do: Repo.get(WorkbenchPrompt, id)
  def get_queued_prompt!(id), do: Repo.get!(QueuedPrompt, id)
  def get_queued_prompt(id), do: Repo.get(QueuedPrompt, id)
  def get_workbench_skill!(id), do: Repo.get!(WorkbenchSkill, id)
  def get_workbench_skill(id), do: Repo.get(WorkbenchSkill, id)
  def get_workbench_knowledge!(id), do: Repo.get!(WorkbenchKnowledge, id)
  def get_workbench_knowledge(id), do: Repo.get(WorkbenchKnowledge, id)
  def get_workbench_knowledge(workbench_id, name),
    do: Repo.get_by(WorkbenchKnowledge, workbench_id: workbench_id, name: name)
  def get_workbench_webhook!(id), do: Repo.get!(WorkbenchWebhook, id)
  def get_workbench_webhook(id), do: Repo.get(WorkbenchWebhook, id)

  def get_workbench_chatbot!(id), do: Repo.get!(WorkbenchChatbot, id)
  def get_workbench_chatbot(id), do: Repo.get(WorkbenchChatbot, id)

  def get_workbench_eval!(id), do: Repo.get!(WorkbenchEval, id)
  def get_workbench_eval(id), do: Repo.get(WorkbenchEval, id)

  def get_workbench_eval_result!(id), do: Repo.get!(WorkbenchEvalResult, id)
  def get_workbench_eval_result(id), do: Repo.get(WorkbenchEvalResult, id)
  def get_workbench_policy!(id), do: Repo.get!(WorkbenchPolicy, id)
  def get_workbench_policy(id), do: Repo.get(WorkbenchPolicy, id)

  @decorate cacheable(cache: @cache_adapter, key: {:wb_policies, id}, ttl: :timer.hours(24))
  def get_workbench_policies(id) do
    WorkbenchPolicy.for_workbench(id)
    |> WorkbenchPolicy.ordered(asc: :id)
    |> Repo.all()
    |> Repo.preload(:policy)
    |> Enum.map(&WorkbenchPolicy.compile/1)
  end

  def flow_association(flow_id, workbench_id) do
    Repo.get_by(FlowWorkbench, flow_id: flow_id, workbench_id: workbench_id)
  end

  def accessible_users(%Workbench{} = workbench) do
    {users, groups} = Console.AI.Authorizable.authorize(workbench)

    User.for_policies(users, groups)
    |> Repo.all()
  end

  @doc """
  Searches a workbench's jobs for a case-insensitive substring of their prompt, newest first.
  A `:filter` further narrows the matching jobs.
  """
  @spec workbench_job_search(binary, binary, keyword) :: {:ok, [WorkbenchJob.t()]}
  def workbench_job_search(q, workbench_id, opts \\ []) do
    filter = Keyword.get(opts, :filter) || & &1

    WorkbenchJob.for_workbench(workbench_id)
    |> WorkbenchJob.search(q)
    |> filter.()
    |> WorkbenchJob.ordered([desc: :inserted_at, desc: :id])
    |> WorkbenchJob.with_limit(Keyword.get(opts, :limit, 5))
    |> Repo.all()
    |> ok()
  end

  @doc """
  Creates or updates a workbench. If attrs contain an id, that record is updated.
  Otherwise if attrs contain a name, looks up by name and updates or creates.
  """
  @spec create_workbench(map, User.t()) :: workbench_resp
  def create_workbench(attrs, %User{} = user) do
    %Workbench{bot_user_id: user.id}
    |> Workbench.changeset(Settings.add_project_id(attrs, user))
    |> allow(user, :write)
    |> when_ok(:insert)
    |> notify(:create, user)
  end

  @doc """
  Updates a workbench.
  """
  @spec update_workbench(map, binary, User.t()) :: workbench_resp
  def update_workbench(attrs, id, %User{} = user) do
    get_workbench!(id)
    |> Repo.preload([:tool_associations, :read_bindings, :write_bindings, :workbench_skills])
    |> allow(user, :write)
    |> when_ok(&Workbench.changeset(&1, override_bot_user(attrs, user)))
    |> when_ok(&allow(&1, user, :write))
    |> when_ok(:update)
    |> notify(:update, user)
  end

  defp override_bot_user(%{override_bot_user: true} = attrs, %User{id: id}),
    do: Map.put(attrs, :bot_user_id, id)
  defp override_bot_user(attrs, _), do: attrs

  defp override_webhook_user(%{override_webhook_user: true} = attrs, %User{id: id}),
    do: Map.put(attrs, :user_id, id)
  defp override_webhook_user(attrs, _), do: attrs

  defp override_chatbot_user(%{override_chatbot_user: true} = attrs, %User{id: id}),
    do: Map.put(attrs, :user_id, id)
  defp override_chatbot_user(attrs, _), do: attrs

  @doc """
  Deletes a workbench.
  """
  @spec delete_workbench(binary, User.t()) :: workbench_resp
  def delete_workbench(id, %User{} = user) do
    get_workbench!(id)
    |> allow(user, :write)
    |> when_ok(:delete)
    |> notify(:delete, user)
  end

  @fork_fields ~w(description system_prompt project_id repository_id agent_runtime_id configuration modes budget skills)a
  @fork_preloads [
    :read_bindings,
    :write_bindings,
    :tool_associations,
    :workbench_skills,
    :workbench_policies,
    :webhooks,
    :crons,
    :prompts,
    workbench_devboxes: :devbox
  ]

  @doc """
  Deep clones a workbench under a new name, copying its configuration, coding agent, rbac, tools, skills,
  saved prompts, policies, webhooks, crons and devboxes.  Job history, memory and knowledge are not copied,
  and the forking user becomes the bot user and actor for all cloned webhooks and crons.

  Requires read access to the source workbench and write access to its project, along with the same
  access checks required to create each association individually.
  """
  @spec fork_workbench(binary, binary, User.t()) :: workbench_resp
  def fork_workbench(id, name, %User{} = user) do
    start_transaction()
    |> add_operation(:source, fn _ ->
      get_workbench!(id)
      |> Repo.preload(@fork_preloads)
      |> allow(user, :read)
    end)
    |> add_operation(:project, fn %{source: %{project_id: project_id}} ->
      # check against the project alone, so copied bindings can't grant the forking user access
      allow(%Workbench{project_id: project_id, read_bindings: [], write_bindings: []}, user, :write)
    end)
    |> add_operation(:workbench, fn %{source: source} ->
      %Workbench{bot_user_id: user.id}
      |> Map.merge(Map.take(source, @fork_fields))
      |> Map.update!(:budget, &reset_budget/1)
      |> Map.update!(:configuration, &fork_configuration/1)
      |> Workbench.changeset(fork_attrs(source, name))
      |> Repo.insert()
    end)
    |> add_operation(:policies, fn %{source: %{workbench_policies: policies}, workbench: wb} ->
      Enum.filter(policies, &is_nil(&1.binding_policy_id))
      |> fork_each(fn p ->
        %WorkbenchPolicy{workbench_id: wb.id, policy_id: p.policy_id, matches: p.matches}
        |> WorkbenchPolicy.changeset()
        |> Repo.insert()
        |> when_ok(&allow(Repo.preload(&1, :policy).policy, user, :read))
      end)
    end)
    |> add_operation(:webhooks, fn %{source: %{webhooks: hooks}, workbench: wb} ->
      fork_each(hooks, fn h ->
        %WorkbenchWebhook{
          workbench_id: wb.id,
          user_id: user.id,
          name: h.name,
          prompt: h.prompt,
          priority: h.priority,
          webhook_id: h.webhook_id,
          issue_webhook_id: h.issue_webhook_id,
          modes: h.modes,
          matches: h.matches
        }
        |> WorkbenchWebhook.changeset()
        |> Repo.insert()
        |> when_ok(fn hook ->
          with {:ok, _} <- hook_access(hook, user),
            do: {:ok, hook}
        end)
      end)
    end)
    |> add_operation(:crons, fn %{source: %{crons: crons}, workbench: wb} ->
      fork_each(crons, fn c ->
        %WorkbenchCron{workbench_id: wb.id, user_id: user.id, crontab: c.crontab, prompt: c.prompt, modes: c.modes}
        |> WorkbenchCron.changeset()
        |> Repo.insert()
      end)
    end)
    |> add_operation(:prompts, fn %{source: %{prompts: prompts}, workbench: wb} ->
      fork_each(prompts, fn p ->
        %WorkbenchPrompt{workbench_id: wb.id, title: p.title, category: p.category, prompt: p.prompt, modes: p.modes}
        |> WorkbenchPrompt.changeset()
        |> Repo.insert()
      end)
    end)
    |> add_operation(:devboxes, fn %{source: %{workbench_devboxes: devboxes}, workbench: wb} ->
      fork_each(devboxes, fn %{devbox: devbox} ->
        with {:ok, _} <- allow(devbox, user, :create) do
          %WorkbenchDevbox{}
          |> WorkbenchDevbox.changeset(%{workbench_id: wb.id, devbox_id: devbox.id})
          |> Repo.insert()
        end
      end)
    end)
    |> execute()
    |> notify_fork(user)
  end

  # copied webhooks need their own events so the cached webhook lists for their sources are evicted
  defp notify_fork({:ok, %{workbench: workbench, webhooks: hooks}}, user) do
    Enum.each(hooks, &notify({:ok, &1}, :create, user))
    notify({:ok, workbench}, :create, user)
  end
  defp notify_fork(error, _), do: error

  # new workbenches get the core infrastructure tools by default, so make a source without any explicit,
  # otherwise its fork would gain tools it never had
  defp fork_configuration(nil), do: fork_configuration(%Workbench.Configuration{})
  defp fork_configuration(%Workbench.Configuration{infrastructure: nil} = conf) do
    %{conf | infrastructure: %Workbench.Configuration.Infrastructure{
      self_service: false,
      services: false,
      stacks: false,
      kubernetes: false,
      pod_logs: false,
      vulnerabilities: false,
      sentinels: false
    }}
  end
  defp fork_configuration(conf), do: conf

  defp fork_attrs(%Workbench{} = source, name) do
    %{
      name: name,
      read_bindings: fork_bindings(source.read_bindings),
      write_bindings: fork_bindings(source.write_bindings),
      tool_associations: Enum.map(source.tool_associations, &%{tool_id: &1.tool_id}),
      workbench_skills: Enum.map(source.workbench_skills, &Map.take(&1, ~w(name description contents subagents)a))
    }
  end

  defp fork_bindings(bindings), do: Enum.map(bindings, &Map.take(&1, ~w(user_id group_id)a))

  defp reset_budget(%Budget{} = budget), do: %{budget | last: nil, last_updated: nil}
  defp reset_budget(budget), do: budget

  defp fork_each(records, fun) do
    Enum.reduce_while(records, {:ok, []}, fn record, {:ok, acc} ->
      case fun.(record) do
        {:ok, res} -> {:cont, {:ok, [res | acc]}}
        err -> {:halt, err}
      end
    end)
  end

  @doc "Creates a policy association for a workbench. Requires write access to the workbench and read access to the policy."
  @spec create_workbench_policy(map, binary, User.t()) :: workbench_policy_resp
  def create_workbench_policy(attrs, workbench_id, %User{} = user) do
    start_transaction()
    |> add_operation(:workbench_policy, fn _ ->
      %WorkbenchPolicy{workbench_id: workbench_id}
      |> WorkbenchPolicy.changeset(attrs)
      |> allow(user, :write)
      |> when_ok(:insert)
    end)
    |> add_operation(:policy, fn %{workbench_policy: workbench_policy} ->
      case workbench_policy |> Repo.preload(:policy) |> Map.fetch!(:policy) do
        %{type: :workbench} = policy -> allow(policy, user, :read)
        _ -> {:error, "workbench policies require a workbench policy"}
      end
    end)
    |> execute(extract: :workbench_policy)
    |> notify(:create, user)
  end

  @doc "Updates a workbench policy association. Requires write access to the workbench and read access to its policy."
  @spec update_workbench_policy(map, binary, User.t()) :: workbench_policy_resp
  def update_workbench_policy(attrs, id, %User{} = user) do
    start_transaction()
    |> add_operation(:update, fn _ ->
      get_workbench_policy!(id)
      |> Repo.preload(:policy)
      |> WorkbenchPolicy.changeset(attrs)
      |> allow(user, :write)
      |> when_ok(:update)
    end)
    |> add_operation(:policy, fn %{update: %{policy: policy}} -> allow(policy, user, :read) end)
    |> execute(extract: :update)
    |> notify(:update, user)
  end

  @doc "Deletes a workbench policy association. Requires write access to the workbench."
  @spec delete_workbench_policy(binary, User.t()) :: workbench_policy_resp
  def delete_workbench_policy(id, %User{} = user) do
    get_workbench_policy!(id)
    |> allow(user, :write)
    |> when_ok(:delete)
    |> notify(:delete, user)
  end

  @doc "Deletes the specified policy association from a workbench. Requires write access to the workbench."
  @spec delete_workbench_policy(binary, binary, User.t()) :: workbench_policy_resp
  def delete_workbench_policy(policy_id, workbench_id, %User{} = user) do
    Repo.get_by!(WorkbenchPolicy, policy_id: policy_id, workbench_id: workbench_id)
    |> allow(user, :write)
    |> when_ok(:delete)
    |> notify(:delete, user)
  end

  @doc """
  Creates a new workbench tool.
  """
  @spec create_tool(map, User.t()) :: tool_resp
  def create_tool(attrs, %User{} = user) do
    %WorkbenchTool{}
    |> WorkbenchTool.changeset(Settings.add_project_id(attrs, user))
    |> allow(user, :write)
    |> when_ok(&validate_cloud_connection(&1, nil, user))
    |> when_ok(:insert)
    |> notify(:create, user)
  end

  @doc """
  Updates an existing workbench tool.
  """
  @spec update_tool(map, binary, User.t()) :: tool_resp
  def update_tool(attrs, id, %User{} = user) do
    get_workbench_tool!(id)
    |> Repo.preload([:read_bindings, :write_bindings])
    |> allow(user, :write)
    |> when_ok(&WorkbenchTool.changeset(&1, attrs))
    |> when_ok(&allow(&1, user, :write))
    |> when_ok(&validate_cloud_connection(&1, &1.data.cloud_connection_id, user))
    |> when_ok(:update)
    |> notify(:update, user)
  end

  # a tool runs with its cloud connection's credentials, so binding one needs read access to it, like using it directly
  defp validate_cloud_connection(%Ecto.Changeset{} = cs, prev, user) do
    case Ecto.Changeset.get_field(cs, :cloud_connection_id) do
      id when is_binary(id) and id != prev ->
        case allow(Settings.get_cloud_connection!(id), scoped_to(user, :settings, :read), :read) do
          {:ok, _} -> {:ok, cs}
          _ -> {:error, "you cannot bind a cloud connection you don't have access to"}
        end
      _ -> {:ok, cs}
    end
  end

  @doc """
  Deletes a workbench tool.
  """
  @spec delete_tool(binary, User.t()) :: tool_resp
  def delete_tool(id, %User{} = user) do
    get_workbench_tool!(id)
    |> allow(user, :write)
    |> when_ok(:delete)
    |> notify(:delete, user)
  end

  @doc """
  Creates or updates a workbench cron. If attrs contain an id for an existing cron
  on the workbench, that record is updated. Otherwise a new cron is created.
  Requires write permission on the workbench.
  """
  @spec create_workbench_cron(map, binary, User.t()) :: cron_resp
  def create_workbench_cron(attrs, workbench_id, %User{id: uid} = user) do
    start_transaction()
    |> add_operation(:cron, fn _ ->
      %WorkbenchCron{workbench_id: workbench_id, user_id: uid}
      |> WorkbenchCron.changeset(attrs)
      |> allow(user, :write)
      |> when_ok(:insert)
    end)
    |> add_operation(:actor, fn %{cron: cron} -> actor_access(cron, user) end)
    |> execute(extract: :cron)
    |> notify(:create, user)
  end

  @doc """
  Updates a workbench cron. Requires write permission on the workbench.
  """
  @spec update_workbench_cron(map, binary, User.t()) :: cron_resp
  def update_workbench_cron(attrs, id, %User{} = user) do
    start_transaction()
    |> add_operation(:cron, fn _ ->
      get_workbench_cron!(id)
      |> WorkbenchCron.changeset(attrs)
      |> allow(user, :write)
      |> when_ok(:update)
    end)
    |> add_operation(:actor, fn %{cron: cron} -> actor_access(cron, user) end)
    |> execute(extract: :cron)
    |> notify(:update, user)
  end

  @doc """
  Deletes a workbench cron. Requires write permission on the workbench.
  """
  @spec delete_workbench_cron(binary, User.t()) :: cron_resp
  def delete_workbench_cron(id, %User{} = user) do
    get_workbench_cron!(id)
    |> allow(user, :write)
    |> when_ok(:delete)
    |> notify(:delete, user)
  end

  @doc """
  Fetches a workbench cron by id. Requires read permission on the workbench.
  """
  @spec fetch_workbench_cron(binary, User.t()) :: cron_resp
  def fetch_workbench_cron(id, %User{} = user) do
    get_workbench_cron!(id)
    |> allow(user, :read)
  end

  @doc """
  Creates a saved prompt for a workbench. Requires read access to the workbench.
  """
  @spec create_workbench_prompt(map, binary, User.t()) :: prompt_resp
  def create_workbench_prompt(attrs, workbench_id, %User{} = user) do
    with {:ok, attrs} <- backfill_prompt_attrs(attrs) do
      %WorkbenchPrompt{workbench_id: workbench_id}
      |> WorkbenchPrompt.changeset(attrs)
      |> allow(user, :read)
      |> when_ok(:insert)
      |> notify(:create, user)
    end
  end

  defp backfill_prompt_attrs(%{title: t, category: c} = attrs) when is_binary(t) and is_binary(c), do: {:ok, attrs}
  defp backfill_prompt_attrs(%{prompt: p} = attrs) do
    [{:user, "I need to generate a decent title and category to describe the following saved prompt:\n```\n#{p}\n```\nUse the given tool to do it for me."}]
    |> Provider.simple_tool_call(SavedPrompt)
    |> case do
      {:ok, %SavedPrompt{title: t, category: c}} -> {:ok, Map.merge(attrs, %{title: t, category: c})}
      err -> err
    end
  end
  defp backfill_prompt_attrs(_), do: {:error, "you need to at least provide a prompt to create a workbench prompt"}

  @doc """
  Updates a saved workbench prompt. Requires read access to the workbench.
  """
  @spec update_workbench_prompt(map, binary, User.t()) :: prompt_resp
  def update_workbench_prompt(attrs, id, %User{} = user) do
    get_workbench_prompt!(id)
    |> WorkbenchPrompt.changeset(attrs)
    |> allow(user, :read)
    |> when_ok(:update)
    |> notify(:update, user)
  end

  @doc """
  Deletes a saved workbench prompt. Requires read access to the workbench.
  """
  @spec delete_workbench_prompt(binary, User.t()) :: prompt_resp
  def delete_workbench_prompt(id, %User{} = user) do
    get_workbench_prompt!(id)
    |> allow(user, :read)
    |> when_ok(:delete)
    |> notify(:delete, user)
  end

  @doc """
  Fetches a saved workbench prompt by id. Requires read permission on the workbench.
  """
  @spec fetch_workbench_prompt(binary, User.t()) :: prompt_resp
  def fetch_workbench_prompt(id, %User{} = user) do
    get_workbench_prompt!(id)
    |> allow(user, :read)
  end

  @doc """
  Creates a saved workbench skill. Requires write access to the workbench.
  """
  @spec create_workbench_skill(map, binary, User.t()) :: skill_resp
  def create_workbench_skill(attrs, workbench_id, %User{} = user) do
    %WorkbenchSkill{workbench_id: workbench_id}
    |> WorkbenchSkill.changeset(attrs)
    |> allow(user, :write)
    |> when_ok(:insert)
    |> notify(:create, user)
  end

  @doc """
  Updates a saved workbench skill. Requires write access to the workbench.
  """
  @spec update_workbench_skill(map, binary, User.t()) :: skill_resp
  def update_workbench_skill(attrs, id, %User{} = user) do
    get_workbench_skill!(id)
    |> WorkbenchSkill.changeset(attrs)
    |> allow(user, :write)
    |> when_ok(:update)
    |> notify(:update, user)
  end

  @doc """
  Deletes a saved workbench skill. Requires write access to the workbench.
  """
  @spec delete_workbench_skill(binary, User.t()) :: skill_resp
  def delete_workbench_skill(id, %User{} = user) do
    get_workbench_skill!(id)
    |> allow(user, :write)
    |> when_ok(:delete)
    |> notify(:delete, user)
  end

  @doc """
  Creates saved workbench knowledge. Requires write access to the workbench.
  """
  @spec create_workbench_knowledge(map, binary, User.t()) :: knowledge_resp
  def create_workbench_knowledge(attrs, workbench_id, %User{} = user) do
    %WorkbenchKnowledge{workbench_id: workbench_id}
    |> WorkbenchKnowledge.changeset(attrs)
    |> allow(user, :write)
    |> when_ok(:insert)
    |> notify(:create, user)
  end

  @doc """
  Updates saved workbench knowledge. Requires write access to the workbench.
  """
  @spec update_workbench_knowledge(map, binary, User.t()) :: knowledge_resp
  def update_workbench_knowledge(attrs, id, %User{} = user) do
    get_workbench_knowledge!(id)
    |> WorkbenchKnowledge.changeset(attrs)
    |> allow(user, :write)
    |> when_ok(:update)
    |> notify(:update, user)
  end

  @doc """
  Deletes saved workbench knowledge. The user variant requires write access.
  The tool variant scopes deletion to a workbench id or job (no authz).
  """
  @spec delete_workbench_knowledge(binary, User.t()) :: knowledge_resp
  @spec delete_workbench_knowledge(binary, binary | WorkbenchJob.t()) :: knowledge_resp
  def delete_workbench_knowledge(id, %User{} = user) do
    get_workbench_knowledge!(id)
    |> allow(user, :write)
    |> when_ok(:delete)
    |> notify(:delete, user)
  end
  def delete_workbench_knowledge(id, %WorkbenchJob{workbench_id: workbench_id}),
    do: delete_workbench_knowledge(id, workbench_id)
  def delete_workbench_knowledge(id, workbench_id) when is_binary(id) and is_binary(workbench_id) do
    case get_workbench_knowledge(id) do
      %WorkbenchKnowledge{workbench_id: ^workbench_id} = knowledge -> Repo.delete(knowledge)
      _ -> {:error, "knowledge not found"}
    end
  end

  @doc """
  Lists knowledge entries for a workbench. Intended for tool use (no authz).
  """
  @spec list_workbench_knowledge(binary) :: [WorkbenchKnowledge.t]
  def list_workbench_knowledge(workbench_id) do
    WorkbenchKnowledge.for_workbench(workbench_id)
    |> WorkbenchKnowledge.ordered()
    |> Repo.all()
  end

  @doc """
  Creates or updates workbench knowledge by name. Creating fails if the workbench
  already has #{@max_knowledge} entries. Intended for tool use (no authz).
  """
  @spec upsert_workbench_knowledge(map, binary) :: knowledge_resp
  def upsert_workbench_knowledge(attrs, workbench_id) do
    start_transaction()
    |> add_operation(:lock, fn _ ->
      {:ok, get_workbench_with_lock!(workbench_id)}
    end)
    |> add_operation(:knowledge, fn _ ->
      name = knowledge_name(attrs)
      case get_workbench_knowledge(workbench_id, name) do
        %WorkbenchKnowledge{} = existing ->
          existing
          |> WorkbenchKnowledge.changeset(attrs)
          |> Repo.update()
        _ ->
          insert_workbench_knowledge(attrs, workbench_id)
      end
    end)
    |> execute(extract: :knowledge)
  end

  @doc """
  Increments usages and stamps last_used_at for a knowledge entry.
  Accepts a knowledge id, a knowledge struct, or a workbench id + name.
  """
  @spec knowledge_used(binary | WorkbenchKnowledge.t) :: knowledge_resp
  def knowledge_used(%WorkbenchKnowledge{id: id}), do: knowledge_used(id)
  def knowledge_used(id) when is_binary(id) do
    case get_workbench_knowledge(id) do
      %WorkbenchKnowledge{} = knowledge -> bump_knowledge_usage(knowledge)
      _ -> {:error, "knowledge not found"}
    end
  end

  @spec knowledge_used(binary, binary) :: knowledge_resp
  def knowledge_used(workbench_id, name) when is_binary(workbench_id) and is_binary(name) do
    case get_workbench_knowledge(workbench_id, name) do
      %WorkbenchKnowledge{} = knowledge -> bump_knowledge_usage(knowledge)
      _ -> {:error, "knowledge not found"}
    end
  end

  defp insert_workbench_knowledge(attrs, workbench_id) do
    count = WorkbenchKnowledge.for_workbench(workbench_id) |> Repo.aggregate(:count, :id)
    if count >= @max_knowledge do
      {:error, "workbench already has #{@max_knowledge} knowledge entries, delete a less-used entry before creating another"}
    else
      %WorkbenchKnowledge{workbench_id: workbench_id}
      |> WorkbenchKnowledge.changeset(attrs)
      |> Repo.insert()
    end
  end

  defp bump_knowledge_usage(%WorkbenchKnowledge{} = knowledge) do
    knowledge
    |> WorkbenchKnowledge.changeset(%{
      usages: (knowledge.usages || 0) + 1,
      last_used_at: DateTime.utc_now() |> DateTime.truncate(:second)
    })
    |> Repo.update()
  end

  defp knowledge_name(attrs) when is_map(attrs),
    do: Map.get(attrs, :name) || Map.get(attrs, "name")

  @doc """
  Creates a workbench eval configuration for a workbench. Requires write access to the workbench.
  At most one eval exists per workbench (enforced by a unique index).
  """
  @spec create_workbench_eval(map, binary, User.t()) :: eval_resp
  def create_workbench_eval(attrs, workbench_id, %User{} = user) do
    %WorkbenchEval{workbench_id: workbench_id}
    |> WorkbenchEval.changeset(attrs)
    |> allow(user, :write)
    |> when_ok(:insert)
    |> notify(:create, user)
  end

  @doc """
  Updates a workbench eval. Requires write access to the workbench.
  """
  @spec update_workbench_eval(map, binary, User.t()) :: eval_resp
  def update_workbench_eval(attrs, id, %User{} = user) do
    get_workbench_eval!(id)
    |> WorkbenchEval.changeset(attrs)
    |> allow(user, :write)
    |> when_ok(:update)
    |> notify(:update, user)
  end

  @doc """
  Deletes a workbench eval. Requires write access to the workbench.
  """
  @spec delete_workbench_eval(binary, User.t()) :: eval_resp
  def delete_workbench_eval(id, %User{} = user) do
    get_workbench_eval!(id)
    |> allow(user, :write)
    |> when_ok(:delete)
    |> notify(:delete, user)
  end

  @doc """
  Fetches a workbench eval by id. Requires read permission on the workbench.
  """
  @spec fetch_workbench_eval(binary, User.t()) :: eval_resp
  def fetch_workbench_eval(id, %User{} = user) do
    get_workbench_eval!(id)
    |> allow(user, :read)
  end

  @doc """
  Persists a workbench eval result and publishes it for downstream automation.
  """
  @spec create_workbench_eval_result(map, WorkbenchEval.t(), WorkbenchJob.t()) ::
          {:ok, WorkbenchEvalResult.t()} | error
  def create_workbench_eval_result(attrs, %WorkbenchEval{id: eval_id}, %WorkbenchJob{id: job_id}) do
    %WorkbenchEvalResult{workbench_eval_id: eval_id, workbench_job_id: job_id}
    |> WorkbenchEvalResult.changeset(attrs)
    |> Repo.insert()
    |> notify(:create)
  end

  @doc """
  Runs an agent on an eval result to update the workbench skills as necessary based on its findings.
  """
  @spec workbench_eval_skill(binary | WorkbenchEvalResult.t(), prompt :: binary | nil, User.t()) :: job_resp
  def workbench_eval_skill(%WorkbenchEvalResult{workbench_job_id: job_id} = eval, prompt, %User{} = user) do
    eval = Repo.preload(eval, [:workbench_job])
    create_workbench_job(%{
      prompt: prompt || "Update the skills as necessary",
      referenced_job_id: job_id,
      type: :skill
    }, get_workbench!(eval.workbench_job.workbench_id), user)
  end

  def workbench_eval_skill(result_id, prompt, %User{} = user) when is_binary(result_id) do
    get_workbench_eval_result!(result_id)
    |> workbench_eval_skill(prompt, user)
  end

  @doc """
  Infers a skill for a job based on the job's conclusion and prompt.
  """
  @spec infer_skill(WorkbenchJob.t() | binary, User.t()) :: job_resp
  def infer_skill(%WorkbenchJob{} = job, %User{} = user) do
    create_workbench_job(%{
      prompt: "No specific guidance provided, update the skills as necessary",
      referenced_job_id: job.id,
      type: :skill
    }, get_workbench!(job.workbench_id), Console.Services.Rbac.preload(user))
  end

  def infer_skill(job_id, user) when is_binary(job_id) do
    get_workbench_job!(job_id)
    |> infer_skill(user)
  end

  @doc """
  Lists all webhooks for a workbench, this view is cached.
  """
  @decorate cacheable(cache: @cache_adapter, key: {:wb_webhooks, webhook_id}, opts: [ttl: @ttl])
  def list_workbench_webhooks(webhook_id) do
    WorkbenchWebhook.for_webhook(webhook_id)
    |> WorkbenchWebhook.prioritized()
    |> Repo.all()
  end

  @decorate cacheable(cache: @cache_adapter, key: {:wb_webhooks_for_issue, issue_webhook_id}, opts: [ttl: @ttl])
  def list_workbench_webhooks_for_issue(issue_webhook_id) do
    WorkbenchWebhook.for_issue_webhook(issue_webhook_id)
    |> WorkbenchWebhook.prioritized()
    |> Repo.all()
  end

  @decorate cacheable(cache: @cache_adapter, key: {:wb_chatbot, chat_conn_id, channel}, opts: [ttl: @ttl])
  def workbench_chatbot(chat_conn_id, channel) do
    Repo.get_by(WorkbenchChatbot, chat_connection_id: chat_conn_id, channel: channel)
  end

  @doc """
  Creates or updates a workbench webhook. If attrs contain an id for an existing
  webhook on the workbench, that record is updated. Otherwise if attrs contain
  workbench_id and name, looks up by name and updates or creates.
  Requires write permission on the workbench.
  """
  @spec create_workbench_webhook(map, binary, User.t()) :: webhook_resp
  def create_workbench_webhook(attrs, workbench_id, %User{id: uid} = user) do
    start_transaction()
    |> add_operation(:webhook, fn _ ->
      %WorkbenchWebhook{workbench_id: workbench_id, user_id: uid}
      |> WorkbenchWebhook.changeset(attrs)
      |> allow(user, :write)
      |> when_ok(:insert)
    end)
    |> add_operation(:access, fn %{webhook: hook} -> hook_access(hook, user) end)
    |> add_operation(:actor, fn %{webhook: hook} -> actor_access(hook, user) end)
    |> execute(extract: :webhook)
    |> notify(:create, user)
  end

  @doc """
  Updates a workbench webhook. Requires write permission on the workbench.
  """
  @spec update_workbench_webhook(map, binary, User.t()) :: webhook_resp
  def update_workbench_webhook(attrs, id, %User{} = user) do
    start_transaction()
    |> add_operation(:webhook, fn _ ->
      get_workbench_webhook!(id)
      |> allow(user, :write)
      |> when_ok(&WorkbenchWebhook.changeset(&1, override_webhook_user(attrs, user)))
      |> when_ok(:update)
    end)
    |> add_operation(:access, fn %{webhook: hook} -> hook_access(hook, user) end)
    |> add_operation(:actor, fn %{webhook: hook} -> actor_access(hook, user) end)
    |> execute(extract: :webhook)
    |> notify(:update, user)
  end

  defp hook_access(%WorkbenchWebhook{} = hook, %User{} = user) do
    Repo.preload(hook, [:webhook, :issue_webhook])
    |> case do
      %WorkbenchWebhook{webhook: %ObservabilityWebhook{} = hook} -> allow(hook, user, :read)
      %WorkbenchWebhook{issue_webhook: %IssueWebhook{} = hook} -> allow(hook, user, :read)
      _ -> {:error, "workbench webhook does not have an observability webhook or issue webhook"}
    end
  end

  defp actor_access(%mod{} = assoc, %User{roles: %{admin: true}}) when mod in [WorkbenchWebhook, WorkbenchChatbot, WorkbenchCron] do
    Repo.preload(assoc, [user: :groups, workbench: [:read_bindings, :write_bindings, project: [:read_bindings, :write_bindings]]])
    |> case do
      %^mod{user: %User{} = user, workbench: %Workbench{} = workbench} ->
        allow(workbench, user, :read)
      _ -> {:error, "workbench #{mod} does not have a user and workbench"}
    end
  end
  defp actor_access(%mod{user_id: id} = assoc, %User{id: id}) when mod in [WorkbenchWebhook, WorkbenchChatbot, WorkbenchCron],
    do: {:ok, assoc}
  defp actor_access(_, _), do: {:error, "invalid association type"}

  @doc """
  Deletes a workbench webhook. Requires write permission on the workbench.
  """
  @spec delete_workbench_webhook(binary, User.t()) :: webhook_resp
  def delete_workbench_webhook(id, %User{} = user) do
    get_workbench_webhook!(id)
    |> allow(user, :write)
    |> when_ok(:delete)
    |> notify(:delete, user)
  end

  @doc """
  Creates a workbench chatbot binding (workbench + chat connection + channel).
  Requires write permission on the workbench and read access to the chat connection.
  """
  @spec create_workbench_chatbot(map, binary, User.t()) :: chatbot_resp
  def create_workbench_chatbot(attrs, workbench_id, %User{id: uid} = user) do
    start_transaction()
    |> add_operation(:chatbot, fn _ ->
      %WorkbenchChatbot{workbench_id: workbench_id, user_id: uid}
      |> WorkbenchChatbot.changeset(attrs)
      |> allow(user, :write)
      |> when_ok(:insert)
    end)
    |> add_operation(:access, fn %{chatbot: bot} -> chat_connection_access(bot, user) end)
    |> add_operation(:actor, fn %{chatbot: bot} -> actor_access(bot, user) end)
    |> execute(extract: :chatbot)
    |> notify(:create, user)
  end

  @doc """
  Updates a workbench chatbot. Requires write permission on the workbench and read access to the chat connection.
  """
  @spec update_workbench_chatbot(map, binary, User.t()) :: chatbot_resp
  def update_workbench_chatbot(attrs, id, %User{} = user) do
    start_transaction()
    |> add_operation(:chatbot, fn _ ->
      get_workbench_chatbot!(id)
      |> allow(user, :write)
      |> when_ok(&WorkbenchChatbot.changeset(&1, override_chatbot_user(attrs, user)))
      |> when_ok(:update)
    end)
    |> add_operation(:access, fn %{chatbot: bot} -> chat_connection_access(bot, user) end)
    |> add_operation(:actor, fn %{chatbot: bot} -> actor_access(bot, user) end)
    |> execute(extract: :chatbot)
    |> notify(:update, user)
  end

  defp chat_connection_access(%WorkbenchChatbot{} = bot, %User{} = user) do
    Repo.preload(bot, [:chat_connection])
    |> case do
      %WorkbenchChatbot{chat_connection: %ChatConnection{} = conn} -> allow(conn, user, :read)
      _ -> {:error, "workbench chatbot does not have a chat connection"}
    end
  end

  @doc """
  Deletes a workbench chatbot. Requires write permission on the workbench.
  """
  @spec delete_workbench_chatbot(binary, User.t()) :: chatbot_resp
  def delete_workbench_chatbot(id, %User{} = user) do
    get_workbench_chatbot!(id)
    |> allow(user, :write)
    |> when_ok(:delete)
    |> notify(:delete, user)
  end

  @whimsey_prompt "Ok generate a clever and whimsical (but not fantastical) phrase to describe the current thing you're working in at most 5 words.  If there are no activities, just base it off the original job prompt."

  def whimsey_text(%WorkbenchJob{} = job) do
    job = Repo.preload(job, [:activities])
    Console.AI.Provider.completion([{:user, @whimsey_prompt}], preface: String.trim(whimsey_prompt(job: job)))
  end

  def whimsey_text(%WorkbenchJobActivity{type: :coding} = activity) do
    activity = Repo.preload(activity, [:thoughts, agent_runs: :pull_requests])
    Console.AI.Provider.completion([{:user, @whimsey_prompt}], preface: String.trim(whimsey_activity_prompt(activity: activity)))
  end

  def whimsey_text(%WorkbenchJobActivity{} = activity) do
    Repo.preload(activity, [:thoughts])
    |> Map.put(:agent_runs, [])
    |> then(&Console.AI.Provider.completion([{:user, @whimsey_prompt}], preface: String.trim(whimsey_activity_prompt(activity: &1))))
  end

  EEx.function_from_file(:defp, :whimsey_activity_prompt, Console.priv_filename(["prompts", "workbench", "whimsey_activity.md.eex"]), [:assigns])
  EEx.function_from_file(:defp, :whimsey_prompt, Console.priv_filename(["prompts", "workbench", "whimsey.md.eex"]), [:assigns])

  @doc """
  Creates a new workbench job for a workbench. Requires read access to the workbench.
  """
  @spec create_workbench_job(map, binary | Workbench.t(), User.t()) :: job_resp
  def create_workbench_job(attrs, %Workbench{id: wid}, %User{} = user),
    do: create_workbench_job(attrs, wid, user)
  def create_workbench_job(attrs, id, %User{} = user) when is_binary(id) do
    start_transaction()
    |> add_operation(:budget, fn _ ->
      bench = get_workbench_with_lock!(id)
      case budget_available?(bench) do
        true -> {:ok, bench}
        false -> {:error, "workbench budget is exhausted"}
      end
    end)
    |> add_operation(:elevation, fn _ -> job_elevation(attrs, user) end)
    |> add_operation(:job, fn %{budget: %Workbench{id: wb_id} = wb, elevation: elevation_id} ->
      %WorkbenchJob{user_id: user.id, workbench_id: wb_id, elevation_id: elevation_id}
      |> WorkbenchJob.changeset(
        attrs
        |> merge_modes(wb.modes, wb)
        |> Map.put(:result, %{working_theory: "", conclusion: ""})
      )
      |> allow(user, :read)
      |> when_ok(:insert)
    end)
    |> add_operation(:attachments, fn %{job: job} ->
      Attachments.create(attrs[:attachments], job.workbench_id, %{workbench_job_id: job.id})
    end)
    |> execute(extract: :job)
    |> notify(:create, user)
  end

  # whoever follows up runs the job as themselves from then on, never under someone else's temporary credential
  defp drop_foreign_elevation(cs, %WorkbenchJob{user_id: id}, %User{id: id}), do: cs
  defp drop_foreign_elevation(cs, _, _), do: Ecto.Changeset.put_change(cs, :elevation_id, nil)

  # only a user who opts in, while elevated in an interactive session, starts a job under their temporary credential
  defp job_elevation(%{elevation_id: id}, user) when is_binary(id) do
    case Console.Deployments.TemporaryCredentials.elevation(user, id) do
      %{elevation: %{request_id: ^id}} -> {:ok, id}
      _ -> {:error, "that isn't a live temporary credential of yours to run this job under"}
    end
  end
  defp job_elevation(_, _), do: {:ok, nil}

  defp merge_modes(attrs, base_modes, %Workbench{modes: workbench_modes}) do
    base_modes
    |> then(&Console.mapify(&1 || %{}))
    |> DeepMerge.deep_merge(compact_modes(attrs[:modes] || %{}))
    |> restrict_kubernetes_modes(Console.mapify(workbench_modes || %{}))
    |> restrict_filesystem_modes(Console.mapify(workbench_modes || %{}))
    |> then(&Map.put(attrs, :modes, &1))
  end

  defp compact_modes(%{} = modes) do
    modes
    |> Console.mapify()
    |> Enum.reject(fn {_, value} -> is_nil(value) end)
    |> Map.new(fn {key, value} -> {key, compact_modes(value)} end)
  end
  defp compact_modes(value), do: value

  defp restrict_kubernetes_modes(%{kubernetes: %{} = job_modes} = modes, workbench_modes) do
    wb_kubernetes = Map.get(workbench_modes, :kubernetes, %{})

    kubernetes =
      job_modes
      |> Map.put(:update, job_modes[:update] && wb_kubernetes[:update])
      |> Map.put(:delete, job_modes[:delete] && wb_kubernetes[:delete])
      |> Map.put(:drain, job_modes[:drain] && wb_kubernetes[:drain])

    %{modes | kubernetes: kubernetes}
  end
  defp restrict_kubernetes_modes(modes, _), do: modes

  # a job can't grant itself file updates its workbench withholds.  deletes are different: the workbench's setting is
  # only the default its jobs start from (merged in as their base modes), and a job may turn them on for itself.
  # applied whether or not the job's modes mention files, since a follow-up merges from modes saved before the
  # workbench may have been restricted.  resolved with the defaults (updates on, deletes off) and stored explicitly, so
  # a job's access doesn't shift if the defaults ever change
  defp restrict_filesystem_modes(modes, workbench_modes) do
    Map.put(modes, :filesystem, %{
      update: WorkbenchJob.file_updates?(modes) && WorkbenchJob.file_updates?(workbench_modes),
      delete: job_file_deletes?(modes, workbench_modes)
    })
  end

  # a job that has never said (one created before file action modes, followed up on with modes saved without them)
  # gets its workbench's default, as a new job does, which is also what the job's prompt options show it
  defp job_file_deletes?(%{filesystem: %{delete: delete}}, _) when is_boolean(delete), do: delete
  defp job_file_deletes?(_, workbench_modes), do: WorkbenchJob.file_deletes?(workbench_modes)

  defp budget_available?(%Workbench{budget: %Budget{} = budget}), do: Budget.available?(budget)
  defp budget_available?(%Workbench{}), do: true

  @spec create_workbench_bot_job(map, Workbench.t) :: job_resp
  def create_workbench_bot_job(attrs, %Workbench{} = bench) do
    bench = Repo.preload(bench, [:bot_user])
    start_transaction()
    |> add_operation(:actor, fn _ ->
      case bench do
        %Workbench{bot_user: %User{} = bot_user} -> {:ok, Console.Services.Rbac.preload(bot_user)}
        _ -> {:error, "workbench does not have a bot user"}
      end
    end)
    |> add_operation(:job, fn %{actor: user} ->
      create_workbench_job(attrs, bench, user)
    end)
    |> execute(extract: :job)
  end

  @spec create_workbench_bot_job(map, binary, WorkbenchWebhook.t() | Monitor.t() | nil) :: job_resp
  def create_workbench_bot_job(attrs, workbench_id, %WorkbenchWebhook{} = hook),
    do: create_workbench_bot_job(attrs, workbench_id, hook, "workbench webhook")
  def create_workbench_bot_job(attrs, workbench_id, %Monitor{} = monitor),
    do: create_workbench_bot_job(attrs, workbench_id, monitor, "monitor")
  def create_workbench_bot_job(_, _, nil), do: {:error, "a bot job needs the webhook or monitor that triggered it"}

  defp create_workbench_bot_job(attrs, workbench_id, %{modes: modes} = source, source_name) do
    source = Repo.preload(source, [:user])
    bench = get_workbench!(workbench_id) |> Repo.preload([:bot_user])
    start_transaction()
    |> add_operation(:actor, fn _ ->
      case {source, bench} do
        {%{user: %User{} = user}, _} -> {:ok, Console.Services.Rbac.preload(user)}
        {_, %Workbench{bot_user: %User{} = bot_user}} -> {:ok, Console.Services.Rbac.preload(bot_user)}
        _ -> {:error, "#{source_name} does not have a bot user"}
      end
    end)
    |> add_operation(:job, fn %{actor: user} ->
      Map.put(attrs, :modes, Console.mapify(modes))
      |> create_workbench_job(bench, user)
    end)
    |> execute(extract: :job)
  end

  @doc """
  Updates a workbench job. Requires read access to the workbench.
  """
  @spec update_workbench_job(map, WorkbenchJob.t() | binary, User.t()) :: job_resp
  def update_workbench_job(attrs, %WorkbenchJob{} = job, %User{} = user) do
    Repo.preload(job, :result)
    |> WorkbenchJob.update_changeset(attrs)
    |> allow(user, :edit)
    |> when_ok(:update)
    |> notify(:update, user)
  end
  def update_workbench_job(attrs, id, user) when is_binary(id) do
    get_workbench_job!(id)
    |> then(&update_workbench_job(attrs, &1, user))
  end
  def update_workbench_job(_, _, _), do: {:error, "you can only update your own jobs"}

  @doc """
  Cancels a workbench job. Requires write access to the job, or for the user to be the owner of the job.
  """
  @spec cancel_workbench_job(binary, User.t()) :: job_resp
  def cancel_workbench_job(id, %User{} = user) do
    start_transaction()
    |> add_operation(:job, fn _ ->
      get_workbench_job!(id)
      |> WorkbenchJob.changeset(%{status: :cancelled})
      |> allow(user, :edit)
      |> when_ok(:update)
    end)
    |> add_operation(:subagents, fn %{job: job} -> cancel_job_subagents(job.id) end)
    |> add_operation(:heartbeat, fn %{job: job} ->
      Console.AI.Workbench.Router.stop(job)
      {:ok, job}
    end)
    |> execute(extract: :job)
    |> notify(:update, user)
  end

  @doc """
  Fails a workbench job. Requires write access to the job, or for the user to be the owner of the job.
  """
  @spec fail_job(WorkbenchJob.t()) :: job_resp
  def fail_job(%WorkbenchJob{} = job) do
    job
    |> WorkbenchJob.changeset(%{status: :failed})
    |> Repo.update()
    |> notify(:update)
  end

  @doc """
  Kicks a job by updating the updated_at timestamp to 20 minutes ago.
  """
  @spec kick_job(WorkbenchJob.t() | binary, User.t()) :: job_resp
  def kick_job(%WorkbenchJob{user_id: id} = job, %User{id: id}) do
    job
    |> Ecto.Changeset.change(%{updated_at: Timex.now() |> Timex.shift(minutes: -20)})
    |> Repo.update()
    |> notify(:update)
  end
  def kick_job(id, user) when is_binary(id) do
    get_workbench_job!(id)
    |> kick_job(user)
  end
  def kick_job(_, _), do: {:error, "you can only kick your own jobs"}

  @doc """
  Requeues an inactive workbench job for processing.
  """
  @spec resume_job(WorkbenchJob.t()) :: job_resp
  def resume_job(%WorkbenchJob{status: status} = job) when status != :running do
    job
    |> WorkbenchJob.changeset(%{status: :pending})
    |> Repo.update()
    |> notify(:update)
  end
  def resume_job(%WorkbenchJob{} = job), do: {:ok, job}

  @doc """
  Marks a workbench job as paused, and cancels its activities so they can be restarted later.
  """
  @spec pause_job(WorkbenchJob.t()) :: job_resp
  def pause_job(%WorkbenchJob{} = job, usage \\ %{}) do
    start_transaction()
    |> add_operation(:job, fn _ ->
      job
      |> WorkbenchJob.changeset(%{status: :paused, usage: usage})
      |> Repo.update()
    end)
    |> add_operation(:activities, fn _ ->
      cancel_job_subagents(job.id)
    end)
    |> execute(extract: :job)
    |> notify(:update)
  end

  @doc """
  Cancels active subagent activities and their running agent runs.
  """
  @spec cancel_job_subagents(WorkbenchJob.t() | binary) :: {:ok, map} | {:error, any}
  def cancel_job_subagents(%WorkbenchJob{id: id}), do: cancel_job_subagents(id)
  def cancel_job_subagents(id) when is_binary(id) do
    start_transaction()
    |> add_operation(:activities, fn _ ->
      WorkbenchJobActivity.for_workbench_job(id)
      |> WorkbenchJobActivity.for_status(:running)
      |> Repo.update_all(set: [status: :cancelled])
      |> ok()
    end)
    |> add_operation(:agent_runs, fn _ ->
      AgentRun.for_workbench_job(id)
      |> AgentRun.for_status(:running)
      |> Repo.update_all(set: [status: :cancelled])
      |> ok()
    end)
    |> execute()
  end

  @doc """
  Heartbeats a job by setting status to running and updating the updated_at timestamp to the current time.
  """
  @spec heartbeat(WorkbenchJob.t(), boolean) :: job_resp
  def heartbeat(%WorkbenchJob{id: id}, boot \\ false) do
    case {get_workbench_job!(id), boot} do
      {job, true} -> mark_running(job)
      {%WorkbenchJob{status: s} = job, _} when s in ~w(successful failed cancelled)a -> {:ok, job}
      {job, _} -> mark_running(job)
    end
  end

  defp mark_running(%WorkbenchJob{status: prev} = job) do
    job
    |> Ecto.Changeset.change(%{status: :running, updated_at: Timex.now()})
    |> Repo.update(allow_stale: true)
    |> notify_status_change(prev)
  end

  @doc """
  Creates a new message for a job. Requires read access to the job.
  """
  @spec create_message(map, binary, User.t()) :: activity_resp
  def create_message(attrs, %WorkbenchJob{} = job, %User{} = user) do
    start_transaction()
    |> add_operation(:idle, fn _ ->
      case WorkbenchJob.idle?(job) do
        true -> {:ok, job}
        false -> {:error, "job is currently active, please wait for it to complete before prompting"}
      end
    end)
    |> add_operation(:job, fn %{idle: job} ->
      job = Repo.preload(job, [:result, :workbench], force: true)
      with {:ok, job} <- allow(job, user, :prompt) do
        %{
          status: :pending,
          error: nil,
          user_id: user.id,
          modes: attrs[:modes],
          result: %{todos: []}
        }
        |> merge_modes(job.modes, job.workbench)
        |> then(&WorkbenchJob.changeset(job, &1))
        |> drop_foreign_elevation(job, user)
        |> Repo.update()
      end
    end)
    |> add_operation(:activity, fn %{job: job} ->
      %WorkbenchJobActivity{
        workbench_job_id: job.id,
        type: :user,
        user_id: user.id,
        status: :successful
      }
      |> WorkbenchJobActivity.changeset(attrs)
      |> Repo.insert()
    end)
    |> add_operation(:attachments, fn %{job: job, activity: activity} ->
      Attachments.create(attrs[:attachments], job.workbench_id, %{
        workbench_job_id: job.id,
        workbench_job_activity_id: activity.id
      })
    end)
    |> execute()
    |> case do
      {:ok, %{activity: activity, job: updated}} ->
        notify_status_change({:ok, updated}, job.status)
        notify({:ok, activity}, :create, user)
      err -> err
    end
  end

  def create_message(attrs, id, %User{} = user) when is_binary(id) do
    get_workbench_job!(id)
    |> then(&create_message(attrs, &1, user))
  end

  @doc """
  Queues a prompt to be sent to a workbench job after `dequeable_at`.
  Requires read/prompt access to the target job.
  """
  @spec create_queued_prompt(map, binary | WorkbenchJob.t(), User.t()) :: queued_prompt_resp
  def create_queued_prompt(attrs, %WorkbenchJob{id: job_id, workbench_id: wid}, %User{id: user_id} = user) do
    start_transaction()
    |> add_operation(:prompt, fn _ ->
      %QueuedPrompt{workbench_job_id: job_id, user_id: user_id}
      |> QueuedPrompt.changeset(attrs)
      |> allow(user, :read)
      |> when_ok(:insert)
    end)
    |> add_operation(:attachments, fn %{prompt: prompt} ->
      Attachments.create(attrs[:attachments], wid, %{queued_prompt_id: prompt.id})
    end)
    |> execute(extract: :prompt)
    |> notify(:create, user)
  end

  def create_queued_prompt(attrs, job_id, %User{} = user) when is_binary(job_id) do
    get_workbench_job!(job_id)
    |> then(&create_queued_prompt(attrs, &1, user))
  end

  @doc """
  Deletes a queued prompt before or after it has been consumed.
  Requires read/prompt access to the target job.
  """
  @spec delete_queued_prompt(binary, User.t()) :: queued_prompt_resp
  def delete_queued_prompt(id, %User{} = user) do
    get_queued_prompt!(id)
    |> allow(user, :read)
    |> when_ok(:delete)
    |> notify(:delete, user)
  end

  @spec dequeue_prompt(QueuedPrompt.t()) :: activity_resp
  def dequeue_prompt(%QueuedPrompt{} = prompt) do
    %{user: user, workbench_job: job} = Repo.preload(prompt, [workbench_job: :workbench, user: [:groups]])

    start_transaction()
    |> add_operation(:consume, fn _ ->
      prompt
      |> QueuedPrompt.changeset(%{consumed_at: DateTime.utc_now()})
      |> Repo.update()
    end)
    |> add_operation(:job, fn %{consume: prompt} ->
      create_message(%{
        prompt: prompt.prompt,
        modes: prompt.modes
      }, job, user)
    end)
    |> add_operation(:attachments, fn %{job: activity} ->
      Attachments.move_queued(prompt.id, activity)
    end)
    |> execute()
    |> case do
      {:ok, %{consume: prompt, job: activity}} ->
        notify({:ok, prompt}, :update)
        {:ok, activity}
      err -> err
    end
  end

  def kick_workbench(%StackRun{status: :successful, id: id} = run) do
    run = Repo.preload(run, :stack)
    WorkbenchJob.for_stack_run(id)
    |> WorkbenchJob.with_limit(1)
    |> Repo.one()
    |> case do
      %WorkbenchJob{modes: %{verification: true}} = job ->
        %PullRequest{} = pr = PullRequest.for_stack_run(id)
                              |> Repo.one!()
        create_queued_prompt(%{
          prompt: String.trim(stack_run_verification_prompt(pr: pr, run: run)),
          dequeable_at: DateTime.utc_now()
        },  job, Users.get_bot!("console"))

      %{} -> {:error, "verification mode is not enabled for this job"}
      nil -> {:error, "no workbench job found for stack run #{id}"}
    end
  end

  def kick_workbench(%PullRequest{status: :merged, service: %Service{} = svc, workbench_job_id: id} = pr)
      when is_binary(id) do
    case Repo.preload(pr, [workbench_job: [user: :groups]]) do
      %PullRequest{workbench_job: %WorkbenchJob{modes: %{verification: true}} = job} ->
        create_queued_prompt(%{
          prompt: String.trim(service_verification_prompt(pr: pr, svc: svc)),
          dequeable_at: DateTime.add(DateTime.utc_now(), 15, :minute)
        }, job, job.user)
      _ -> {:error, "verification mode is not enabled for this job"}
    end
  end

  def kick_workbench(_), do: :ok

  EEx.function_from_file(
    :defp,
    :stack_run_verification_prompt,
    "priv/prompts/workbench/stack_run_verification.md.eex",
    [:assigns]
  )

  EEx.function_from_file(
    :defp,
    :service_verification_prompt,
    "priv/prompts/workbench/service_verification.md.eex",
    [:assigns]
  )

  @doc """
  Creates a new message for the job associated with a pull request.
  """
  @spec pr_followup(map, binary, User.t()) :: activity_resp
  def pr_followup(attrs, url, %User{} = user) do
    Repo.get_by(PullRequest, url: url)
    |> Repo.preload([:workbench_job])
    |> case do
      %PullRequest{workbench_job: %WorkbenchJob{} = job} ->
        create_message(attrs, job, user)
      _ ->
        {:error, "pull request not found"}
    end
  end

  @doc """
  Queues a prompt for the job associated with a pull request.
  """
  @spec pr_queued_prompt(map, binary, User.t()) :: queued_prompt_resp
  def pr_queued_prompt(attrs, url, %User{} = user) do
    Repo.get_by(PullRequest, url: url)
    |> Repo.preload([:workbench_job])
    |> case do
      %PullRequest{workbench_job: %WorkbenchJob{} = job} ->
        create_queued_prompt(attrs, job, user)
      _ ->
        {:error, "pull request not found"}
    end
  end

  @doc """
  Creates a new activity for a job, and bookkeeps job status and timestamp.
  """
  @spec create_job_activity(map, WorkbenchJob.t()) :: activity_resp
  def create_job_activity(attrs, %WorkbenchJob{} = job) do
    start_transaction()
    |> add_operation(:activity, fn _ ->
      %WorkbenchJobActivity{workbench_job_id: job.id}
      |> WorkbenchJobActivity.changeset(attrs)
      |> Repo.insert()
    end)
    |> add_operation(:job, fn _ ->
      Ecto.Changeset.change(job, %{status: :running, updated_at: DateTime.utc_now()})
      |> Repo.update()
    end)
    |> execute()
    |> case do
      {:ok, %{activity: activity, job: updated}} ->
        notify_status_change({:ok, updated}, job.status)
        notify({:ok, activity}, :create)
      err -> err
    end
  end

  @doc """
  Updates an existing activity for a job.
  """
  @spec update_job_activity(map, WorkbenchJobActivity.t()) :: activity_resp
  def update_job_activity(attrs, %WorkbenchJobActivity{} = activity) do
    activity
    |> WorkbenchJobActivity.changeset(attrs)
    |> Repo.update()
    |> notify(:update)
  end

  @doc """
  Approves and calls a workbench function call encapsulated in the current activity.

  Atomically claims the activity as running before invoking the external action so
  concurrent approvals cannot execute it twice and no database lock is held during
  network I/O.
  """
  @spec approve_job_activity(binary, User.t()) :: activity_resp
  def approve_job_activity(activity_id, %User{} = user) when is_binary(activity_id) do
    start_transaction()
    |> add_operation(:activity, fn _ ->
      lock_job_activity!(activity_id)
      |> allow(user, :approve)
    end)
    |> add_operation(:claim, fn
      %{activity: %WorkbenchJobActivity{type: type} = activity} when is_action(type) ->
        WorkbenchJobActivity.changeset(activity, %{
          status: :running,
          user_id: user.id
        })
        |> Repo.update()
      _ -> {:error, "activity does not support action approval"}
    end)
    |> execute(extract: :claim)
    |> when_ok(&execute_approved_activity(&1, user))
    |> notify(:update)
  end

  defp execute_approved_activity(
    %WorkbenchJobActivity{type: :function, result: %{function_call: %{} = call}} = activity,
    _user
  ) do
    get_workbench_tool!(call.tool_id)
    |> FunctionCall.call_function(call.input)
    |> case do
      {:ok, output} ->
        WorkbenchJobActivity.changeset(activity, %{status: :successful, result: %{output: output}})
      {:error, err} ->
        WorkbenchJobActivity.changeset(activity, %{
          status: :failed,
          result: %{error: "Internal function calling error: #{inspect(err)}"}
        })
    end
    |> Repo.update()
  end

  defp execute_approved_activity(
    %WorkbenchJobActivity{type: :exec, result: %{kube_exec: %KubeShell{} = shell}} = activity,
    user
  ) do
    Task.Supervisor.start_child(Console.AI.TaskSupervisor, fn ->
      case KubeShell.invoke(%{shell | activity: activity}, user) do
        {:ok, result} ->
          WorkbenchJobActivity.changeset(activity, %{status: :successful, result: %{output: result}})
        {:error, err} ->
          WorkbenchJobActivity.changeset(activity, %{
            status: :failed,
            result: %{error: "Kubernetes shell execution failed: #{inspect(err)}"}
          })
      end
      |> Repo.update()
      |> notify(:update)
    end)

    {:ok, activity}
  end

  defp execute_approved_activity(
    %WorkbenchJobActivity{type: :kubernetes, result: %{kube_drain: %KubeDrain{} = drain}} = activity,
    user
  ) do
    case KubeDrain.invoke(drain, user) do
      {:ok, _} ->
        WorkbenchJobActivity.changeset(activity, %{
          status: :successful,
          result: %{output: "Node #{drain.node} drained successfully"}
        })
      {:error, {:http_error, _, %{"message" => msg}}} ->
        WorkbenchJobActivity.changeset(activity, %{
          status: :failed,
          result: %{error: "Kubernetes node drain failed: #{msg}"}
        })
      {:error, err} ->
        WorkbenchJobActivity.changeset(activity, %{
          status: :failed,
          result: %{error: "Kubernetes node drain failed: #{inspect(err)}"}
        })
    end
    |> Repo.update()
  end

  defp execute_approved_activity(
    %WorkbenchJobActivity{type: :kubernetes, result: %{kube_request: %KubeRequest{} = request}} = activity,
    user
  ) do
    case KubeRequest.invoke(request, user) do
      {:ok, %{} = output} ->
        output
        |> KUtils.sanitize_kube_resource()
        |> KUtils.redact_secret()
        |> JSON.encode!()
        |> then(&WorkbenchJobActivity.changeset(activity, %{status: :successful, result: %{output: &1}}))
      {:error, {:http_error, _, %{"message" => msg}}} ->
        WorkbenchJobActivity.changeset(activity, %{
          status: :failed,
          result: %{error: "K8s request failed: #{msg}"}
        })
      {:error, {:http_error, _, err}} ->
        WorkbenchJobActivity.changeset(activity, %{
          status: :failed,
          result: %{error: "K8s request failed: #{inspect(err)}"}
        })
      {:error, err} ->
        WorkbenchJobActivity.changeset(activity, %{
          status: :failed,
          result: %{error: "Internal kubernetes request error: #{inspect(err)}"}
        })
    end
    |> Repo.update()
  end

  defp execute_approved_activity(_, _),
    do: {:error, "activity does not support function calling"}

  def auto_approve_activity(%WorkbenchJobActivity{id: id, result: %{auto_approve: true}}, %User{} = user),
    do: approve_job_activity(id, user)
  def auto_approve_activity(%WorkbenchJobActivity{} = activity, _), do: {:ok, activity}

  @doc """
  Rejects a job activity by marking it rejected and setting the output to the reason.

  Locks the activity row for update and re-checks needs_approval before writing so a
  concurrent approve cannot be overwritten by a stale reject (or vice versa).
  """
  @spec reject_job_activity(binary | nil, binary, User.t()) :: activity_resp
  def reject_job_activity(reason \\ nil, activity_id, %User{} = user) when is_binary(activity_id) do
    start_transaction()
    |> add_operation(:activity, fn _ ->
      lock_job_activity!(activity_id)
      |> allow(user, :approve)
    end)
    |> add_operation(:reject, fn
      %{activity: %WorkbenchJobActivity{status: :needs_approval} = activity} ->
        WorkbenchJobActivity.changeset(activity, %{
          status: :rejected,
          user_id: user.id,
          result: %{output: reason || "Execution rejected by user"}
        })
        |> Repo.update()
      _ ->
        {:error, "activity must be in needs approval status to be approved"}
    end)
    |> execute(extract: :reject)
    |> notify(:update)
  end

  defp lock_job_activity!(id),
    do: Repo.get!(WorkbenchJobActivity.with_lock(), id)

  @doc """
  Associates an agent run with a workbench activity: inserts the join row (idempotent) and sets
  `agent_run_id` and `status: :running` on the activity.
  """
  @spec associate_agent_run(WorkbenchJobActivity.t(), binary) :: activity_resp
  def associate_agent_run(%WorkbenchJobActivity{} = activity, run_id) when is_binary(run_id) do
    start_transaction()
    |> add_operation(:association, fn _ ->
      %WorkbenchJobActivityAgentRun{}
      |> WorkbenchJobActivityAgentRun.changeset(%{
        workbench_job_activity_id: activity.id,
        agent_run_id: run_id
      })
      |> Repo.insert(on_conflict: :nothing, conflict_target: [:workbench_job_activity_id, :agent_run_id])
    end)
    |> add_operation(:activity, fn _ ->
      activity
      |> WorkbenchJobActivity.changeset(%{status: :running, agent_run_id: run_id})
      |> Repo.update()
    end)
    |> execute(extract: :activity)
    |> notify(:update)
  end

  @doc """
  Saves a list of canvas blocks to a job activity.
  """
  @spec save_canvas([map], binary,  WorkbenchJobActivity.t()) :: {:ok, WorkbenchJobActivity.t(), WorkbenchJob.t()} | {:error, any()}
  def save_canvas(blocks, output, %WorkbenchJobActivity{} = activity) when is_list(blocks) do
    %WorkbenchJobActivity{workbench_job: %WorkbenchJob{} = job} =
      Repo.preload(activity, workbench_job: [:result, :user])

    blocks = Console.mapify(blocks)

    with :ok <- Toolchain.validate_all(job, canvas_tool_queries(blocks), job.user) do
      start_transaction()
      |> add_operation(:activity, fn _ ->
        update_job_activity(%{status: :successful, result: %{output: output, canvas: blocks}}, activity)
      end)
      |> add_operation(:job, fn _ ->
        job
        |> WorkbenchJob.changeset(%{result: %{canvas: blocks}})
        |> Repo.update()
      end)
      |> execute()
      |> case do
        {:ok, %{activity: activity, job: job}} ->
          notify({:ok, job}, :update)
          {:ok, activity, job}

        err ->
          err
      end
    end
  end

  defp canvas_tool_queries(blocks) do
    Enum.flat_map(blocks, fn block ->
      type = map_get(block, :type)
      query_type = query_type(type)
      content = map_get(block, :content) || %{}
      graph = map_get(content, query_type) || %{}
      query = map_get(graph, :query)

      case {query_type, query} do
        {type, %{} = query} when not is_nil(type) ->
          [{type, map_get(query, :tool_name), map_get(query, :tool_args) || %{}}]

        _ ->
          []
      end
    end)
  end

  defp query_type(type) when type in [:metrics, "metrics"], do: :metrics
  defp query_type(type) when type in [:logs, "logs"], do: :logs
  defp query_type(type) when type in [:traces, "traces"], do: :traces
  defp query_type(_), do: nil

  defp map_get(%{} = map, key) when is_atom(key),
    do: Map.get(map, key) || Map.get(map, Atom.to_string(key))

  defp map_get(_, _), do: nil

  @doc """
  Updates the status of a job, and creates a new recording the change made.
  """
  @spec update_job_status(%{status: map, prompt: binary, output: binary}, WorkbenchJob.t()) :: activity_resp
  def update_job_status(%{status: %{} = status, prompt: prompt, output: output} = args, %WorkbenchJob{} = job)
    when is_binary(prompt) and is_binary(output) do
    %{result: result} = Repo.preload(job, :result)
    start_transaction()
    |> add_operation(:result, fn _ ->
      WorkbenchJobResult.changeset(result, status)
      |> Repo.update()
    end)
    |> add_operation(:activity, fn _ ->
      status =
        TextDiff.format(result.working_theory || "", status[:working_theory] || "", color: true)
        |> IO.iodata_to_binary()
        |> then(&Map.put(status, :diff, &1))
      create_job_activity(%{
        status: :successful,
        type: :memo,
        prompt: prompt,
        result: %{output: output, job_update: status},
        tool_call: args[:tool_call]
      }, job)
    end)
    |> execute()
    |> case do
      {:ok, %{activity: activity, result: result}} ->
        notify({:ok, %{job | result: result}}, :update)
        notify({:ok, activity}, :update)
      err -> err
    end
  end
  def update_job_status(_, _), do: {:error, "invalid input struct for job status update"}

  @spec complete_job(map, WorkbenchJob.t()) :: job_resp
  def complete_job(attrs, %WorkbenchJob{} = job) do
    start_transaction()
    |> add_operation(:activity, fn _ ->
      create_job_activity(%{
        status: :successful,
        type: :conclusion,
        prompt: "completing job...",
        result: %{output: attrs[:conclusion] || "no conclusion provided"}
      }, job)
    end)
    |> add_operation(:job, fn _ ->
      Repo.preload(job, :result)
      |> WorkbenchJob.changeset(%{
        status: :successful,
        completed_at: DateTime.utc_now(),
        result: Console.mapify(attrs)
      })
      |> Console.Repo.update()
    end)
    |> execute(extract: :job)
    |> notify(:update)
  end

  @doc """
  Saves usage records for a workbench job.
  """
  @spec save_usage(WorkbenchJob.t(), map) :: job_resp
  def save_usage(%WorkbenchJob{} = job, usage) do
    usage = AIUsage.sanitize(usage)

    start_transaction()
    |> add_operation(:job, fn _ ->
      job
      |> WorkbenchJob.changeset(%{usage: usage})
      |> Repo.update()
    end)
    |> add_operation(:budget, fn _ ->
      update_budget(job.workbench_id, usage)
    end)
    |> execute(extract: :job)
    |> notify(:update)
  end

  @doc """
  Atomically consumes a quantity from a workbench's budget.
  """
  @spec update_budget(Workbench.t() | binary, map) :: workbench_resp
  def update_budget(%Workbench{id: id}, usage), do: update_budget(id, usage)
  def update_budget(id, %{} = usage) when is_binary(id) do
    start_transaction()
    |> add_operation(:fetch, fn _ -> {:ok, get_workbench_with_lock!(id)} end)
    |> add_operation(:workbench, fn
      %{fetch: %Workbench{budget: %Budget{enabled: true} = budget} = workbench} ->
        new_budget = Budget.consume(budget, budget_quantity(budget, usage))
        workbench
        |> Workbench.changeset(%{budget: Console.mapify(new_budget)})
        |> Repo.update()
      %{fetch: %Workbench{} = bench} -> {:ok, bench}
    end)
    |> execute(extract: :workbench)
  end

  defp budget_quantity(%Budget{unit: :dollar}, usage), do: Map.get(usage, :total_cost)
  defp budget_quantity(%Budget{unit: :token}, usage), do: Map.get(usage, :total_tokens)

  @doc """
  Fails a job with an error message.
  """
  @spec fail_job(binary, WorkbenchJob.t()) :: job_resp
  def fail_job(error, %WorkbenchJob{} = job, usage \\ %{}) when is_binary(error) do
    usage = AIUsage.sanitize(usage)

    start_transaction()
    |> add_operation(:job, fn _ ->
      WorkbenchJob.changeset(job, %{
        status: :failed,
        completed_at: DateTime.utc_now(),
        error: error,
        usage: usage
      })
      |> Repo.update()
    end)
    |> add_operation(:subagents, fn _ -> cancel_job_subagents(job.id) end)
    |> add_operation(:budget, fn _ -> update_budget(job.workbench_id, usage) end)
    |> execute(extract: :job)
    |> notify(:update)
  end

  @doc """
  Updates the knowledge_updated_at timestamp for a job.
  """
  @spec knowledge_updated(WorkbenchJob.t()) :: job_resp
  def knowledge_updated(%WorkbenchJob{} = job) do
    job
    |> WorkbenchJob.changeset(%{knowledge_updated_at: DateTime.utc_now()})
    |> Repo.update()
    |> notify(:update)
  end

  defp notify({:ok, %Workbench{} = workbench}, :create, user),
    do: handle_notify(PubSub.WorkbenchCreated, workbench, actor: user)
  defp notify({:ok, %Workbench{} = workbench}, :update, user),
    do: handle_notify(PubSub.WorkbenchUpdated, workbench, actor: user)
  defp notify({:ok, %Workbench{} = workbench}, :delete, user),
    do: handle_notify(PubSub.WorkbenchDeleted, workbench, actor: user)
  defp notify({:ok, %WorkbenchJob{} = job}, :create, user),
    do: handle_notify(PubSub.WorkbenchJobCreated, job, actor: user)
  defp notify({:ok, %WorkbenchJob{} = job}, :update, user),
    do: handle_notify(PubSub.WorkbenchJobUpdated, job, actor: user)
  defp notify({:ok, %WorkbenchTool{} = tool}, :create, user),
    do: handle_notify(PubSub.WorkbenchToolCreated, tool, actor: user)
  defp notify({:ok, %WorkbenchTool{} = tool}, :update, user),
    do: handle_notify(PubSub.WorkbenchToolUpdated, tool, actor: user)
  defp notify({:ok, %WorkbenchTool{} = tool}, :delete, user),
    do: handle_notify(PubSub.WorkbenchToolDeleted, tool, actor: user)
  defp notify({:ok, %WorkbenchCron{} = cron}, :create, user),
    do: handle_notify(PubSub.WorkbenchCronCreated, cron, actor: user)
  defp notify({:ok, %WorkbenchCron{} = cron}, :update, user),
    do: handle_notify(PubSub.WorkbenchCronUpdated, cron, actor: user)
  defp notify({:ok, %WorkbenchCron{} = cron}, :delete, user),
    do: handle_notify(PubSub.WorkbenchCronDeleted, cron, actor: user)
  defp notify({:ok, %WorkbenchPrompt{} = prompt}, :create, user),
    do: handle_notify(PubSub.WorkbenchPromptCreated, prompt, actor: user)
  defp notify({:ok, %WorkbenchPrompt{} = prompt}, :update, user),
    do: handle_notify(PubSub.WorkbenchPromptUpdated, prompt, actor: user)
  defp notify({:ok, %WorkbenchPrompt{} = prompt}, :delete, user),
    do: handle_notify(PubSub.WorkbenchPromptDeleted, prompt, actor: user)
  defp notify({:ok, %QueuedPrompt{} = prompt}, :create, user),
    do: handle_notify(PubSub.WorkbenchQueuedPromptCreated, prompt, actor: user)
  defp notify({:ok, %QueuedPrompt{} = prompt}, :delete, user),
    do: handle_notify(PubSub.WorkbenchQueuedPromptDeleted, prompt, actor: user)
  defp notify({:ok, %WorkbenchSkill{} = skill}, :create, user),
    do: handle_notify(PubSub.WorkbenchSkillCreated, skill, actor: user)
  defp notify({:ok, %WorkbenchSkill{} = skill}, :update, user),
    do: handle_notify(PubSub.WorkbenchSkillUpdated, skill, actor: user)
  defp notify({:ok, %WorkbenchSkill{} = skill}, :delete, user),
    do: handle_notify(PubSub.WorkbenchSkillDeleted, skill, actor: user)
  defp notify({:ok, %WorkbenchKnowledge{} = knowledge}, :create, user),
    do: handle_notify(PubSub.WorkbenchKnowledgeCreated, knowledge, actor: user)
  defp notify({:ok, %WorkbenchKnowledge{} = knowledge}, :update, user),
    do: handle_notify(PubSub.WorkbenchKnowledgeUpdated, knowledge, actor: user)
  defp notify({:ok, %WorkbenchKnowledge{} = knowledge}, :delete, user),
    do: handle_notify(PubSub.WorkbenchKnowledgeDeleted, knowledge, actor: user)
  defp notify({:ok, %WorkbenchEval{} = eval}, :create, user),
    do: handle_notify(PubSub.WorkbenchEvalCreated, eval, actor: user)
  defp notify({:ok, %WorkbenchEval{} = eval}, :update, user),
    do: handle_notify(PubSub.WorkbenchEvalUpdated, eval, actor: user)
  defp notify({:ok, %WorkbenchEval{} = eval}, :delete, user),
    do: handle_notify(PubSub.WorkbenchEvalDeleted, eval, actor: user)
  defp notify({:ok, %WorkbenchWebhook{} = webhook}, :create, user),
    do: handle_notify(PubSub.WorkbenchWebhookCreated, webhook, actor: user)
  defp notify({:ok, %WorkbenchWebhook{} = webhook}, :update, user),
    do: handle_notify(PubSub.WorkbenchWebhookUpdated, webhook, actor: user)
  defp notify({:ok, %WorkbenchWebhook{} = webhook}, :delete, user),
    do: handle_notify(PubSub.WorkbenchWebhookDeleted, webhook, actor: user)
  defp notify({:ok, %WorkbenchChatbot{} = chatbot}, :create, user),
    do: handle_notify(PubSub.WorkbenchChatbotCreated, chatbot, actor: user)
  defp notify({:ok, %WorkbenchChatbot{} = chatbot}, :update, user),
    do: handle_notify(PubSub.WorkbenchChatbotUpdated, chatbot, actor: user)
  defp notify({:ok, %WorkbenchChatbot{} = chatbot}, :delete, user),
    do: handle_notify(PubSub.WorkbenchChatbotDeleted, chatbot, actor: user)
  defp notify({:ok, %WorkbenchPolicy{} = policy}, :create, user),
    do: handle_notify(PubSub.WorkbenchPolicyCreated, policy, actor: user)
  defp notify({:ok, %WorkbenchPolicy{} = policy}, :update, user),
    do: handle_notify(PubSub.WorkbenchPolicyUpdated, policy, actor: user)
  defp notify({:ok, %WorkbenchPolicy{} = policy}, :delete, user),
    do: handle_notify(PubSub.WorkbenchPolicyDeleted, policy, actor: user)
  defp notify({:ok, %WorkbenchJobActivity{} = activity}, :create, user),
    do: slim_notify(PubSub.WorkbenchJobActivityCreated, activity, actor: user)
  defp notify(pass, _, _), do: pass

  def notify({:ok, %WorkbenchJobThought{} = thought}, :create),
    do: slim_notify(PubSub.WorkbenchJobThoughtCreated, thought)
  def notify({:ok, %WorkbenchJobActivity{} = activity}, :create),
    do: slim_notify(PubSub.WorkbenchJobActivityCreated, activity)
  def notify({:ok, %WorkbenchEvalResult{} = result}, :create),
    do: handle_notify(PubSub.WorkbenchEvalResultCreated, result)
  def notify({:ok, %WorkbenchJob{} = job}, :update),
    do: slim_notify(PubSub.WorkbenchJobUpdated, job)
  def notify({:ok, %WorkbenchJobActivity{} = activity}, :update),
    do: slim_notify(PubSub.WorkbenchJobActivityUpdated, activity)
  def notify({:ok, %QueuedPrompt{} = prompt}, :update),
    do: handle_notify(PubSub.WorkbenchQueuedPromptUpdated, prompt)
  def notify(pass, _), do: pass

  defp notify_status_change({:ok, %WorkbenchJob{status: status}} = pass, status), do: pass
  defp notify_status_change(pass, _), do: notify(pass, :update)

  # Events are copied into a task per consumer and sent to every node, while callers often hold the
  # engine's fully preloaded job, so only publish what subscribers render. Callers get the original back.
  defp slim_notify(event, resource, additional \\ %{}) do
    with {:ok, _} <- handle_notify(event, slim(resource), additional),
      do: {:ok, resource}
  end

  defp slim(%WorkbenchJob{} = job), do: unload(job, [:result])
  defp slim(%WorkbenchJobActivity{} = activity),
    do: unload(activity, [:user, :attachments, :agent_run, :agent_runs])
  defp slim(%WorkbenchJobThought{activity: %WorkbenchJobActivity{} = activity} = thought),
    do: %{unload(thought, [:tool, :activity]) | activity: unload(activity, [])}
  defp slim(%WorkbenchJobThought{} = thought), do: unload(thought, [:tool])

  defp unload(%schema{} = struct, keep) do
    (schema.__schema__(:associations) -- keep)
    |> Enum.reduce(struct, fn field, acc ->
      %{cardinality: cardinality} = schema.__schema__(:association, field)
      Map.put(acc, field, %Ecto.Association.NotLoaded{__field__: field, __owner__: schema, __cardinality__: cardinality})
    end)
  end
end
