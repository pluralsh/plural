defmodule Console.AI.Workbench.Subagents.History do
  use Console.AI.Workbench.Subagents.Base
  alias Console.Schema.{WorkbenchJob, WorkbenchJobActivity}
  alias Console.AI.Tools.Workbench.{Codemode, Result, Search, Scratchpad}
  alias Console.AI.Workbench.{Environment}
  import Console.AI.Workbench.Environment, only: [engine_opts: 1]

  require EEx

  def run(%WorkbenchJobActivity{prompt: prompt} = activity, %WorkbenchJob{} = job, %Environment{} = environment) do
    tools(environment, job)
    |> MemoryEngine.new(20,
      engine_opts(environment) ++ [
        system_prompt: &String.trim(system_prompt(engine: &1)),
        acc: %{},
        callback: &callback(activity, environment, &1),
        continue_msg: cont_msg()
      ]
    )
    |> MemoryEngine.reduce([{:user, prompt}], &reducer/2)
    |> case do
      {:ok, attrs} -> attrs
      {:error, error} -> %{status: :failed, result: %{error: "error running memory subagent: #{inspect(error)}"}}
    end
  end

  defp reducer(messages, _) do
    case Enum.find(messages, &match?(%Result{}, &1)) do
      %Result{output: output} -> {:halt, %{
        status: :successful,
        result: %{output: output}
      }}
      _ -> last_message(messages, & {:cont, %{status: :failed, result: %{error: &1}}})
    end
  end

  def tools(%Environment{skills: skills} = environment, job) do
    job = Repo.preload(job, [referenced_job: [activities: :thoughts]])
    skills = Environment.subagent_skills(skills, :memory)
    skill_knowledge_tools(job, skills) ++ search_tools(environment, :history) ++ [
      Scratchpad,
      %Search{activities: job.referenced_job.activities},
      Result
    ]
    |> Codemode.mount(job, environment.policies)
  end

  EEx.function_from_file(:defp, :system_prompt, Console.priv_filename(["prompts", "workbench", "memory.md.eex"]), [:assigns])
end
