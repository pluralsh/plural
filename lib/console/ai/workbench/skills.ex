defmodule Console.AI.Workbench.Skill do
  @type t :: %__MODULE__{}

  defstruct [:id, :name, :description, :contents, subagents: []]

  def subagent?(%__MODULE__{subagents: [_ | _] = subagents}, subagent) do
    Enum.map(subagents, & String.downcase("#{&1}"))
    |> Enum.member?("#{subagent}")
  end
  def subagent?(_, _), do: true
end

defmodule Console.AI.Workbench.Skills.Builtins do
  alias Console.AI.Workbench.Skill

  # recompile when a skill is edited, as their contents are read into the module
  for file <- ~w(canvas filesystem sandbox-scripting sandbox-builtins) do
    @external_resource Console.priv_filename(["prompts", "workbench", "skills", "#{file}.md"])
  end

  @canvas File.read!(Console.priv_filename(["prompts", "workbench", "skills", "canvas.md"]))
  @filesystem File.read!(Console.priv_filename(["prompts", "workbench", "skills", "filesystem.md"]))
  @sandbox_scripting File.read!(Console.priv_filename(["prompts", "workbench", "skills", "sandbox-scripting.md"]))
  @sandbox_builtins File.read!(Console.priv_filename(["prompts", "workbench", "skills", "sandbox-builtins.md"]))

  def builtins() do
    [
      %Skill{
        name: "canvas",
        description: "guidance on how to use the canvas tool to build a dashboard",
        contents: @canvas,
        subagents: [:canvas, :orchestrator]
      }
    ] ++ filesystem()
  end

  @doc "How to write scripts for the python sandbox, which every agent gets as they all have it"
  @spec sandbox_scripting() :: Skill.t
  def sandbox_scripting() do
    %Skill{
      name: "sandbox-scripting",
      description: "how to do a whole investigation step in one python sandbox script, to save turns and tokens: looping over targets, following leads, paging, and saving data for later",
      contents: @sandbox_scripting
    }
  end

  defp filesystem() do
    case Console.PseudoFS.enabled?() do
      true ->
        [%Skill{
          name: "filesystem",
          description: "how to read, write and search the persistent workbench filesystem from the python sandbox, and how to organize files in it",
          contents: @filesystem,
          subagents: [:orchestrator, :infrastructure, :observability, :monitoring]
        }, %Skill{
          name: "sandbox-builtins",
          description: "reference for the python sandbox's builtin functions: glob, grep, read_csv, write_csv, read_yaml and extract_archive",
          contents: @sandbox_builtins,
          subagents: [:orchestrator, :infrastructure, :observability, :monitoring]
        }]
      false -> []
    end
  end
end

defmodule Console.AI.Workbench.Skills do
  alias Console.Schema.{Workbench, GitRepository, WorkbenchSkill}
  alias Console.Deployments.Git
  alias Console.AI.Workbench.Skill

  @spec skills(Workbench.t) :: {:ok, [Skill.t]} | Console.error
  def skills(%Workbench{
    repository: %GitRepository{} = repository,
    skills: %Workbench.Skills{ref: ref, files: files},
    workbench_skills: db_skills
  }) do
    with {:ok, contents} <- Git.fetch(repository, ref) do
      Enum.filter(contents, &skill_file?(&1, files))
      |> Enum.reduce_while([], fn {file, skill}, acc ->
        case parse_skill(file, skill) do
          {:ok, skill} -> {:cont, [skill | acc]}
          {:error, _} = err -> {:halt, err}
        end
      end)
      |> case do
        skills when is_list(skills) ->
          Enum.concat(skills, convert_db_skills(db_skills))
          |> then(&{:ok, &1})
        {:error, _} = err -> err
      end
    end
  end
  def skills(%Workbench{workbench_skills: db_skills}), do: {:ok, convert_db_skills(db_skills)}

  def plural?(name, %Workbench{workbench_skills: [_ | _] = db}),
    do: Enum.any?(db, fn %WorkbenchSkill{name: n} -> n == name end)
  def plural?(_name, _workbench), do: false

  defp skill_file?({file, _}, files) do
    cond do
      is_list(files) and file in files -> true
      String.ends_with?(file, "/SKILL.md") -> true
      true -> false
    end
  end

  def skill_file(name, %Workbench{repository: %GitRepository{} = r, skills: %Workbench.Skills{ref: ref, files: files}}) do
    with {:ok, contents} <- Git.fetch(r, ref) do
      Enum.filter(contents, &skill_file?(&1, files))
      |> Enum.find(fn {file, skill} ->
        case parse_skill(file, skill) do
          {:ok, %Skill{name: ^name}} -> true
          _ -> false
        end
      end)
      |> case do
        {filename, _} -> {:ok, {r, ref.ref, Path.join([ref.folder, filename])}}
        _ -> {:error, "skill not found in git"}
      end
    end
  end
  def skill_file(_, _), do: {:error, "this workbench doesn't have git based skills configured"}

  defp convert_db_skills(db_skills) when is_list(db_skills) do
    Enum.map(db_skills, fn %WorkbenchSkill{id: id, name: name, subagents: subagents, description: description, contents: contents} ->
      %Skill{
        id: id,
        name: name,
        subagents: subagents,
        description: description,
        contents: contents
      }
    end)
  end
  defp convert_db_skills(_), do: []

  @metadata_regex ~r/\A---[ \t]*\r?\n(.*?)\r?\n---[ \t]*(?:\r?\n|\z)(.*)\z/s

  def parse_skill(file, skill) when is_binary(skill) do
    with {:regex, [_, meta, contents]} <- {:regex, Regex.run(@metadata_regex, skill)},
         {:yaml, {:ok, %{"name" => name, "description" => description} = meta}} <- {:yaml, Console.Utils.Yaml.decode(meta)} do
      {:ok, %Skill{
        name: String.trim(name),
        description: String.trim(description),
        contents: String.trim(contents),
        subagents: parse_subagents(meta["subagents"])
      }}
    else
      {:regex, _} ->
        {:error, "could not parse skill in file #{file}, no metadata block found"}
      {:yaml, {:error, err}} ->
        {:error, "could not parse skill in file #{file}, invalid yaml block: #{inspect(err)}"}
      {:yaml, _} -> {:error, "could not parse skill in file #{file}, invalid yaml block"}
    end
  end

  defp parse_subagents(subagents) when is_list(subagents), do: subagents
  defp parse_subagents(subagents) when is_binary(subagents) do
    String.split(subagents, ",")
    |> Enum.map(&String.trim/1)
    |> Enum.map(&String.downcase/1)
  end
  defp parse_subagents(_), do: []
end
