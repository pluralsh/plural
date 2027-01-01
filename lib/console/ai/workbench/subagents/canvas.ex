defmodule Console.AI.Workbench.Subagents.Canvas do
  use Console.AI.Workbench.Subagents.Base
  alias Console.Schema.{WorkbenchJob, WorkbenchJobActivity}
  alias Console.AI.Tools.Workbench.{
    Codemode,
    Result,
    Scratchpad,
    History
  }
  alias Console.AI.Tools.Workbench.Canvas.{
    Canvas,
    MarkdownBlock,
    SectionBlock,
    MetricsBlock,
    LogsBlock,
    TracesBlock,
    PieBlock,
    BarBlock,
    Empty
  }
  alias Console.AI.Workbench.Environment
  import Console.AI.Workbench.Environment, only: [engine_opts: 1]

  require EEx

  @spec run(WorkbenchJobActivity.t(), WorkbenchJob.t(), Environment.t()) :: binary
  def run(%WorkbenchJobActivity{prompt: prompt} = activity, %WorkbenchJob{}, %Environment{} = environment) do
    tools(environment)
    |> MemoryEngine.new(20, engine_opts(environment) ++ [
      system_prompt: String.trim(system_prompt()),
      acc: %{},
      callback: &callback(activity, environment, &1),
      continue_msg: cont_msg()
    ])
    |> MemoryEngine.reduce([{:user, prompt}], &reducer/2)
    |> case do
      {:ok, output} -> output
      {:error, error} -> "error running canvas subagent: #{inspect(error)}"
    end
  end

  defp reducer(messages, _) do
    case Enum.find(messages, &match?(%Result{}, &1)) do
      %Result{output: output} -> {:halt, output}
      _ -> last_message(messages, & {:cont, "Failed to complete canvas subagent: #{&1}"})
    end
  end

  defp tools(%Environment{skills: skills, job: job, activities: activities} = env) do
    skills = Environment.subagent_skills(skills, :canvas)
    skill_knowledge_tools(job, skills) ++ search_tools(env, :canvas) ++ [
      Scratchpad,
      Result,
      Canvas,
      MarkdownBlock,
      SectionBlock,
      %MetricsBlock{env: env},
      %LogsBlock{env: env},
      %TracesBlock{env: env},
      PieBlock,
      BarBlock,
      %History{job: job, activities: activities},
      Empty
    ]
    |> Codemode.mount(job, env.policies)
  end

  EEx.function_from_file(:defp, :system_prompt, Console.priv_filename(["prompts", "workbench", "canvas.md.eex"]), [])
end
