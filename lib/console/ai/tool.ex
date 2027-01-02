defmodule Console.AI.Tool do
  alias Console.Schema.{
    DeploymentSettings,
    User,
    Flow,
    Service,
    Stack,
    Cluster,
    AiInsight,
    AgentSession,
    ChatThread,
    InfraResearch,
    AgentRuntime,
    WorkbenchJob
  }
  alias Console.AI.Chat.Knowledge
  alias Console.Deployments.{Git, Settings, Agents}
  alias Console.Deployments.Policy, as: PolicySvc
  alias Console.Deployments.Policy.Input, as: PolicyInput

  @type t :: %__MODULE__{}

  defmodule Approval do
    defstruct [:reason]

    def new([_ | _] = reasons) do
      struct(__MODULE__, reason: "Automatically approved due to: #{PolicySvc.policy_reason(reasons, "approval granted")}")
    end
    def new(reason), do: struct(__MODULE__, reason: reason)

    def attrs(%__MODULE__{reason: reason}), do: %{approval_reason: reason, auto_approve: true}
    def attrs(_), do: %{}
  end

  defmodule Policy do
    @type t :: %__MODULE__{
      regexes: [Regex.t],
      ignore: [String.t],
      name: String.t,
      policy: String.t,
      policy_id: String.t
    }
    defstruct [:regexes, :ignore, :name, :policy, :policy_id]

    def matches?(%__MODULE__{regexes: [_ | _] = regexes, ignore: ignore}, name) do
      cond do
        is_list(ignore) and name in ignore -> false
        is_list(regexes) and Enum.any?(regexes, &Regex.match?(&1, name)) -> true
        true -> false
      end
    end
    def matches?(%__MODULE__{ignore: [_ | _] = ignore}, name), do: name not in ignore
    def matches?(_, _), do: true
  end

  defmodule Context do
    alias Console.Schema.{AgentSession, Flow, User, AiInsight, Stack, Cluster, Service, InfraResearch, AgentRuntime, WorkbenchJob}
    @type t :: %__MODULE__{
      flow: Flow.t,
      user: User.t,
      insight: AiInsight.t,
      stack: Stack.t,
      cluster: Cluster.t,
      service: Service.t,
      session: AgentSession.t,
      thread: ChatThread.t,
      research: InfraResearch.t,
      runtime: AgentRuntime.t,
      job: WorkbenchJob.t
    }

    defstruct [:flow, :user, :insight, :stack, :cluster, :service, :session, :thread, :research, :runtime, :job]

    def new(args), do: struct(__MODULE__, args)
  end

  defstruct [:id, :name, :arguments, pending: false]

  @callback json_schema() :: map
  @callback name() :: atom
  @callback description() :: binary
  @callback changeset(struct, map) :: Ecto.Changeset.t
  @callback implement(struct) :: {:ok, term} | Console.error
  @doc """
  The json schema of a tool's output once decoded.  Only define it for tools whose output is machine readable: it's what
  makes a tool callable from the python sandbox (see `Console.AI.Tools.Workbench.Codemode`), where a script gets the
  decoded value rather than text.  Like the other callbacks it takes the tool struct, or nothing for tools used as bare
  modules.
  """
  @callback output_schema(struct) :: map | nil
  @callback output_schema() :: map | nil
  @optional_callbacks output_schema: 0, output_schema: 1

  @ctx {__MODULE__, :context}

  def context(), do: Process.get(@ctx)

  def context(attrs), do: Process.put(@ctx, struct(Context, attrs))

  @doc "Installs a context captured with `context/0` in another process, for tools that run outside the agent's own"
  @spec restore(Context.t | nil) :: term
  def restore(ctx), do: Process.put(@ctx, ctx)

  def upsert(attrs) do
    case Process.get(@ctx) do
      %Context{} = ctx -> Process.put(@ctx, Map.merge(ctx, Map.new(attrs)))
      _ -> context(attrs)
    end
  end

  def actor() do
    case Process.get(@ctx) do
      %Context{user: %User{} = user} -> user
      _ -> nil
    end
  end

  @spec parent() :: Knowledge.parent | nil
  def parent() do
    case Process.get(@ctx) do
      %Context{flow:     %Flow{} = flow} -> flow
      %Context{service:  %Service{flow: %Flow{} = flow}} -> flow
      %Context{service:  %Service{} = svc} -> svc
      %Context{research: %InfraResearch{} = research} -> research
      %Context{stack:    %Stack{} = stack} -> stack
      %Context{cluster:  %Cluster{} = cluster} -> cluster
      %Context{insight:  %AiInsight{service: %Service{} = svc}} -> svc
      %Context{insight:  %AiInsight{stack: %Stack{} = stack}} -> stack
      %Context{insight:  %AiInsight{cluster: %Cluster{} = cluster}} -> cluster
      %Context{job:      %WorkbenchJob{} = job} -> job
      _ -> nil
    end
  end

  def flow() do
    case Process.get(@ctx) do
      %Context{flow: %Flow{} = flow} -> flow
      _ -> nil
    end
  end

  def session() do
    case Process.get(@ctx) do
      %Context{session: %AgentSession{} = session} -> session
      _ -> nil
    end
  end

  def insight() do
    case Process.get(@ctx) do
      %Context{insight: %AiInsight{} = insight} -> insight
      _ -> nil
    end
  end

  def thread() do
    case Process.get(@ctx) do
      %Context{thread: %ChatThread{} = thread} -> thread
      _ -> nil
    end
  end

  def name(t) when is_atom(t), do: "#{t.name()}"
  def name(%tool{} = t), do: tool.name(t)

  def description(t) when is_atom(t), do: t.description()
  def description(%tool{} = t), do: tool.description(t)

  def json_schema(t) when is_atom(t), do: t.json_schema()
  def json_schema(%tool{} = t), do: tool.json_schema(t)

  @doc "The json schema of a tool's decoded output, or nil if it only returns text"
  @spec output_schema(atom | struct) :: map | nil
  def output_schema(t) when is_atom(t) do
    case exports?(t, 0) do
      true -> t.output_schema()
      false -> nil
    end
  end
  def output_schema(%tool{} = t) do
    case exports?(tool, 1) do
      true -> tool.output_schema(t)
      false -> nil
    end
  end

  @doc "Whether a tool's output is machine readable, and so usable from code"
  @spec structured?(atom | struct) :: boolean
  def structured?(tool), do: is_map(output_schema(tool))

  defp exports?(mod, arity), do: Code.ensure_loaded?(mod) and function_exported?(mod, :output_schema, arity)

  def policy(tool, input, [_ | _] = policies) do
    with [_ | _] = pols <- Enum.filter(policies, &Policy.matches?(&1, name(tool))) do
      case PolicySvc.compile_policies(:workbench, pols) do
        {:ok, engine, path} -> validate_policy(engine, path, tool, input, pols)
        err -> err
      end
    else
      _ -> {:ok, tool}
    end
  end
  def policy(tool, _, _), do: {:ok, tool}

  defp validate_policy(engine, path, tool, input, policies) do
    Enum.map(policies, & &1.policy_id)
    |> then(&PolicySvc.eval_policy(engine, maybe_actor(%{"tool" => input, "tool_name" => name(tool)}), &1, path))
    |> case do
      {:ok, %{"deny" => [_ | _] = denials}} -> {:error, "Policy denied: #{PolicySvc.policy_reason(denials)}"}
      {:ok, %{"approve" => [_ | _] = approvals}} ->
        case tool do
          %{approval: _} = tool -> {:ok, %{tool | approval: Approval.new(approvals)}}
          _ -> {:ok, tool}
        end
      {:error, _} = err -> err
      _ -> {:ok, tool}
    end
  end

  defp maybe_actor(input), do: Map.put(input, "actor", PolicyInput.actor(actor()))

  def validate(tool, input) when is_atom(tool) do
    struct(tool, %{})
    |> tool.changeset(input)
    |> Ecto.Changeset.apply_action(:update)
  end

  def validate(%tool{} = t, input) do
    tool.changeset(t, input)
    |> Ecto.Changeset.apply_action(:update)
  end

  def implement(tool, input) when is_atom(tool), do: tool.implement(input)
  def implement(%tool{}, input), do: tool.implement(input)

  def scm_connection() do
    case Settings.cached() do
      %DeploymentSettings{ai: %{tools: %{create_pr: %{connection_id: id}}}} when is_binary(id) ->
        Git.get_scm_connection(id)
      _ -> Git.default_scm_connection()
    end
  end

  def agent_runtime() do
    case Process.get(@ctx) do
      %Context{runtime: %AgentRuntime{} = runtime} -> runtime
      _ -> Agents.default_runtime()
    end
  end
end
