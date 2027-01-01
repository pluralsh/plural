defmodule Console.AI.Workbench.Subagents.Infrastructure do
  use Console.AI.Workbench.Subagents.Base
  alias Console.Schema.{WorkbenchJob, WorkbenchJobActivity, Workbench, User}
  alias Console.AI.Tools.Workbench.{
    DescribeComponent,
    Result,
    Scratchpad,
    History,
    Codemode,
    Infrastructure.ApiDiscovery,
    Infrastructure.ApiSpec,
    Infrastructure.RawKubeGet,
    Infrastructure.RawKubeList,
    Infrastructure.Cluster,
    Infrastructure.ClusterList,
    Infrastructure.ClusterTags,
    Infrastructure.Projects,
    Infrastructure.ClusterServices,
    Infrastructure.ServiceInspect,
    Infrastructure.StackList,
    Infrastructure.StackInspect,
    Infrastructure.PodLogs,
    Infrastructure.Vulns,
    Infrastructure.Manifests,
    Infrastructure.StateSearch,
    Sentinel.FetchSentinelRun,
    Sentinel.FetchSentinelRunJob,
    Sentinel.ListSentinels,
    Sentinel.ListSentinelRuns,
    Sentinel.ListSentinelRunJobs
  }
  alias Console.AI.Tools.Agent.{ServiceComponent, Stack}
  alias Console.AI.Workbench.{Environment, FileCache, Tools}
  import Console.AI.Workbench.Environment, only: [engine_opts: 1]

  require EEx

  def run(%WorkbenchJobActivity{prompt: prompt} = activity, %WorkbenchJob{} = job, %Environment{} = environment) do
    tools = tools(job, environment, FileCache.new())

    MemoryEngine.new(tools, 50,
      engine_opts(environment) ++ [
        system_prompt: &String.trim(system_prompt(
          cloud_tools: has_cloud_tools?(environment),
          docker_tools: has_docker_tools?(environment),
          sentinel_tools: has_sentinel_tools?(job),
          engine: &1
        )),
        acc: %{},
        continue_msg: cont_msg(),
        tool_search: length(tools) > 10,
        pre_enable: [Result | skill_knowledge_pre_enable()],
        callback: &callback(activity, environment, &1)
      ]
    )
    |> MemoryEngine.reduce([{:user, prompt}], &reducer/2)
    |> case do
      {:ok, attrs} -> attrs
      {:error, error} -> %{status: :failed, result: %{error: "error running infrastructure subagent: #{inspect(error)}"}}
    end
  end

  def tools(%WorkbenchJob{} = job, %Environment{} = environment),
    do: tools(job, environment, FileCache.new())

  defp reducer(messages, _) do
    case Enum.find(messages, &match?(%Result{}, &1)) do
      %Result{output: output} -> {:halt, %{
        status: :successful,
        result: %{output: output}
      }}
      _ -> last_message(messages, & {:cont, %{status: :failed, result: %{error: &1}}})
    end
  end

  def tools(%WorkbenchJob{workbench: bench, user: user}, %Environment{skills: skills, job: job, activities: activities} = environment, %FileCache{} = cache) do
    skills = Environment.with_builtins(skills) |> Environment.subagent_skills(:infrastructure)

    core_tools(job, environment)
    |> Enum.concat(vuln_tools(bench, user))
    |> Enum.concat(sentinel_tools(bench, user))
    |> Enum.concat(manifests_tools(bench, job, user, cache))
    |> Enum.concat(search_tools(environment, :infrastructure))
    |> Enum.concat(skill_knowledge_tools(job, skills) ++ [
      Scratchpad,
      %History{job: job, activities: activities},
      Result
    ])
    |> Codemode.mount(job, environment.policies)
  end

  def core_tools(%WorkbenchJob{workbench: bench, user: user} = job, %Environment{} = environment) do
    svc_tools(bench, job, user)
    |> Enum.concat(stack_tools(bench, user))
    |> Enum.concat(k8s_tools(bench, user))
    |> Enum.concat(pod_logs_tools(bench, user))
    |> Enum.concat(Tools.cloud_tools(environment.tools))
    |> Enum.concat(Tools.docker_tools(environment.tools))
  end

  defp has_cloud_tools?(%Environment{tools: tools}), do: Tools.cloud_tools(tools) != []
  defp has_cloud_tools?(tools), do: Tools.cloud_tools(tools) != []

  defp has_docker_tools?(%Environment{tools: tools}), do: Tools.docker_tools(tools) != []

  defp svc_tools(%Workbench{configuration: %{infrastructure: %{services: true}}}, %WorkbenchJob{} = job, user) do
    if_vector_store_enabled(ServiceComponent) ++ [
      %ServiceInspect{user: user, job: job},
      %ClusterServices{user: user, job: job},
      %Cluster{user: user},
      %ClusterList{user: user},
      %ClusterTags{user: user},
      %Projects{user: user}
    ]
  end
  defp svc_tools(_, _, _), do: []

  defp stack_tools(%Workbench{configuration: %{infrastructure: %{stacks: true}}}, user) do
    if_vector_store_enabled(Stack) ++ [
      %StackInspect{user: user},
      %StackList{user: user},
      %StateSearch{user: user}
    ]
  end
  defp stack_tools(_, _), do: []

  defp k8s_tools(%Workbench{configuration: %{infrastructure: %{kubernetes: true}}}, %User{} = user) do
    [
      DescribeComponent,
      %ApiDiscovery{user: user},
      %ApiSpec{user: user},
      %RawKubeGet{user: user},
      %RawKubeList{user: user}
    ]
  end
  defp k8s_tools(_, _), do: []

  defp pod_logs_tools(%Workbench{configuration: %{infrastructure: %{pod_logs: true}}}, %User{} = user),
    do: [%PodLogs{user: user}]
  defp pod_logs_tools(_, _), do: []

  defp manifests_tools(%Workbench{configuration: %{infrastructure: %{services: s, stacks: st}}}, %WorkbenchJob{} = job, %User{} = user, %FileCache{} = cache) do
    case s || st do
      true -> [%Manifests{user: user, cache: cache, job: job}]
      _ -> []
    end
  end
  defp manifests_tools(_, _, _, _), do: []

  defp vuln_tools(%Workbench{configuration: %{infrastructure: %{vulnerabilities: true}}}, %User{} = user), do: [%Vulns{user: user}]
  defp vuln_tools(_, _), do: []

  @doc "Read-only tools for inspecting sentinels and their run results"
  def sentinel_tools(%Workbench{configuration: %{infrastructure: %{sentinels: true}}}, %User{} = user) do
    [
      %ListSentinels{user: user},
      %ListSentinelRuns{user: user},
      %FetchSentinelRun{user: user},
      %ListSentinelRunJobs{user: user},
      %FetchSentinelRunJob{user: user}
    ]
  end
  def sentinel_tools(_, _), do: []

  defp has_sentinel_tools?(%WorkbenchJob{workbench: bench, user: user}), do: sentinel_tools(bench, user) != []

  EEx.function_from_file(:defp, :system_prompt, Console.priv_filename(["prompts", "workbench", "infrastructure.md.eex"]), [:assigns])
end
