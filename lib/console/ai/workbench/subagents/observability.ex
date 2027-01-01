defmodule Console.AI.Workbench.Subagents.Observability do
  use Console.AI.Workbench.Subagents.Base
  alias Console.Schema.{Workbench, WorkbenchJob, WorkbenchJobActivity, User}
  alias Console.AI.Tools.Workbench.{ObservabilityResult, Codemode, History, Infrastructure.PodLogs, Scratchpad}
  alias Console.AI.Tools.Workbench.Monitoring
  alias Console.AI.Tools.Workbench.Observability.Plrl
  alias Console.AI.Workbench.{Environment, MCP, Tools}
  import Console.AI.Workbench.Environment, only: [engine_opts: 1]

  require EEx

  def run(%WorkbenchJobActivity{prompt: prompt} = activity, %WorkbenchJob{}, %Environment{} = environment) do
    tools = tools(environment)

    MemoryEngine.new(tools, 50,
      engine_opts(environment) ++ [
        system_prompt: &String.trim(system_prompt(engine: &1)),
        acc: %{},
        callback: &callback(activity, environment, &1),
        tool_search: length(tools) > 10,
        pre_enable: [%ObservabilityResult{} | skill_knowledge_pre_enable()],
        continue_msg: cont_msg(ObservabilityResult.name())
      ]
    )
    |> MemoryEngine.reduce([{:user, prompt}], &reducer(&1, &2, environment))
    |> case do
      {:ok, attrs} -> attrs
      {:error, error} -> %{status: :failed, result: %{error: "error running observability subagent: #{inspect(error)}"}}
    end
  end

  defp reducer(messages, _, %Environment{}) do
    case Enum.find(messages, &match?(%ObservabilityResult{}, &1)) do
      %ObservabilityResult{} = result ->
        {:halt,
         %{
           status: :successful,
           result: Console.mapify(result) |> Map.drop([:id, :job, :user])
         }}

      _ -> last_message(messages, & {:cont, %{status: :failed, result: %{error: &1}}})
    end
  end

  def tools(%Environment{job: %WorkbenchJob{user: user}} = environment), do: tools(environment, user)
  def tools(%Environment{skills: skills, tools: tools, job: job, activities: activities} = environment, user) do
    skills = Environment.with_builtins(skills) |> Environment.subagent_skills(:observability)

    core_tools(job, environment, user)
    |> Enum.concat(MCP.expand_tools(Environment.subagent_tools(tools, :observability), job))
    |> Enum.concat(search_tools(environment, :observability))
    |> Enum.concat(pod_logs_tools(job, user))
    |> Enum.concat(Monitoring.read_tools(job))
    |> Enum.concat(skill_knowledge_tools(job, skills) ++ [
      Scratchpad,
      %ObservabilityResult{job: job, user: user},
      %History{job: job, activities: activities}
    ])
    |> Codemode.mount(job, environment.policies)
  end

  def core_tools(%WorkbenchJob{user: user} = job, %Environment{tools: tools}), do: core_tools(job, tools, user)
  def core_tools(%WorkbenchJob{} = job, %Environment{tools: tools}, user), do: core_tools(job, tools, user)
  def core_tools(%WorkbenchJob{} = job, tools, user) when is_list(tools) or is_map(tools) do
    Tools.obs_tools(tools)
    |> Enum.concat(plrl_log_tools(job, user))
    |> Enum.concat(plrl_metric_tools(job))
  end

  defp plrl_log_tools(%WorkbenchJob{workbench: %Workbench{configuration: %{observability: %{logs: true}}}}, %User{} = user) do
    [
      %Plrl.Logs{user: user},
      %Plrl.LogsAggregate{user: user},
      %Plrl.LogLabels{user: user}
    ]
  end
  defp plrl_log_tools(_, _), do: []

  defp pod_logs_tools(%Workbench{configuration: %{infrastructure: %{pod_logs: true}}}, %User{} = user),
    do: [%PodLogs{user: user}]
  defp pod_logs_tools(_, _), do: []

  defp plrl_metric_tools(%WorkbenchJob{workbench: %Workbench{configuration: %{observability: %{metrics: true}}}}),
    do: [Plrl.Metrics, Plrl.MetricsSearch, Plrl.MetricsLabelSearch]
  defp plrl_metric_tools(_), do: []

  EEx.function_from_file(:defp, :system_prompt, Console.priv_filename(["prompts", "workbench", "observability.md.eex"]), [:assigns])
end
