defmodule Console.AI.Tools.Workbench.Codemode do
  use Console.AI.Tools.Workbench.Base
  alias Console.AI.Tools.Workbench.OutputType
  alias Console.AI.Tools.Workbench.Output
  alias Console.AI.Tool
  alias Console.Schema.{Workbench, WorkbenchJob}
  alias Console.Deployments.Workbenches
  alias Console.AI.Workbench.{Filesystem, SandboxPool}

  require EEx

  @max_output_bytes 100_000
  # every tool, file and import call suspends the sandbox; monty's default cap of 1000 is low for scripts that walk a
  # directory or page through a tool, and the time limit already bounds a run
  @max_suspensions 10_000
  @max_runtime_ms :timer.minutes(1)
  @max_wait_ms :timer.minutes(2)

  embedded_schema do
    field(:tools, {:array, :map}, virtual: true)
    field(:policies, {:array, :map}, virtual: true)
    field(:workbench_id, :binary_id, virtual: true)
    field(:max_memory, :integer, virtual: true)
    field(:file_updates, :boolean, virtual: true, default: true)
    field(:file_deletes, :boolean, virtual: true, default: false)
    field(:python, :string)
  end

  @doc """
  Builds the sandbox tool for a job, applying its workbench's sandbox limits and what the job's file action modes allow
  it to do to the workbench filesystem
  """
  @spec new(WorkbenchJob.t, keyword) :: %__MODULE__{}
  def new(%WorkbenchJob{workbench_id: wid} = job, attrs \\ []) do
    defaults = [
      tools: [],
      workbench_id: wid,
      max_memory: max_memory(job),
      file_updates: WorkbenchJob.file_updates?(job) and workbench_allows?(job, &WorkbenchJob.file_updates?/1),
      # a job may turn deletes on even when its workbench defaults them off, so only updates are capped by it
      file_deletes: WorkbenchJob.file_deletes?(job)
    ]

    struct(__MODULE__, Keyword.merge(defaults, attrs))
  end

  # a running job's modes were capped by its workbench when it was created or last prompted.  if the workbench has been
  # restricted since, honor that from the next sandbox call rather than the next message
  defp workbench_allows?(%WorkbenchJob{workbench: %Workbench{modes: modes}}, allowed?), do: allowed?.(modes)
  defp workbench_allows?(_, _), do: true

  defp max_memory(%WorkbenchJob{workbench: %Workbench{} = workbench}), do: Workbench.sandbox_memory(workbench)
  defp max_memory(_), do: Workbench.sandbox_memory(nil)

  def name(_), do: "python_sandbox"
  def description(%__MODULE__{tools: tools, workbench_id: wid} = codemode) do
    code_mode_prompt(
      tools: tools || [],
      filesystem: Filesystem.enabled?(wid),
      file_updates: codemode.file_updates,
      file_deletes: codemode.file_deletes,
      fs_root: Filesystem.root(),
      uploads: Filesystem.virtual(Filesystem.uploads())
    )
  end

  @json_schema Console.priv_file!("tools/workbench/codemode.json") |> Jason.decode!()

  def json_schema(_), do: @json_schema

  def changeset(model, attrs) do
    model
    |> cast(attrs, [:python])
    |> validate_required([:python])
  end

  def implement(%__MODULE__{tools: tools, policies: policies, python: python} = codemode) do
    # the agent reuses this tool for every turn of a job, so check the workbench as it is now, not as it was when the
    # job started: a user may have turned file updates or deletes off mid-investigation
    codemode = with_current_file_access(codemode)

    with_scratch_dir(fn scratch ->
      run_sandbox(codemode, python, build_funcs(tools, policies), mounts(scratch))
    end)
  end

  defp run_sandbox(codemode, python, funcs, mounts) do
    SandboxPool.run(fn ->
      ExMonty.Sandbox.run(
        python,
        [
          functions: Map.merge(funcs, fs_funcs(codemode)),
          mounts: mounts,
          callback_timeout: @max_runtime_ms,
          limits: %{
            # execution-time budget (always enforced)
            max_duration_secs: 60.0,
            # per-workbench memory limit, see Workbench.sandbox_memory/1
            max_memory: codemode.max_memory || Workbench.sandbox_memory(nil),
            # call stack depth limit
            max_recursion_depth: 100,
            max_suspensions: @max_suspensions
          }
        ] ++ fs_os(codemode)
      )
    end, @max_wait_ms)
    |> case do
      {:ok, result, stdo} ->
        Output.json(
          %{result: ExMonty.Elixirable.to_elixir(result), stdout: stdo},
          "return fewer fields or summarize the result",
          @max_output_bytes
        )

      {:error, :busy} ->
        {:error, "The python sandbox is at capacity, try again shortly or proceed without it"}

      {:error, err} ->
        {:error, "Failed to execute Python code: #{inspect(err)}"}
    end
  end

  defp build_funcs(tools, policies) do
    Map.new(tools, fn tool ->
      {Tool.name(tool), fn args, kwargs -> exec_tool(arguments(args, kwargs), tool, policies) end}
    end)
  end

  defp arguments([], kwargs) when is_map(kwargs), do: {:ok, kwargs}

  defp arguments([arguments], kwargs) when is_map(arguments) and kwargs == %{},
    do: {:ok, arguments}

  defp arguments(_, _),
    do:
      {:error, :value_error, "tool arguments must be keyword arguments or a single dictionary"}

  defp exec_tool({:error, type, message}, _, _), do: {:error, type, message}

  defp exec_tool({:ok, args}, tool, policies) do
    with {:ok, impl} <- Tool.policy(tool, args, policies),
         {:ok, parsed} <- Tool.validate(impl, args),
         {:ok, res} <- Tool.implement(impl, parsed) do
      {:ok, OutputType.convert(tool, res)}
    else
      {:error, err} ->
        {:error, :value_error, "Failed to execute tool: #{Tool.name(tool)}: #{inspect(err)}"}
    end
  end

  defp fs_funcs(%__MODULE__{workbench_id: wid} = codemode) do
    case Filesystem.enabled?(wid) do
      true -> Filesystem.functions(wid, file_access(codemode))
      false -> %{}
    end
  end

  # relative paths resolve against the workbench root, and imports are answered from its scripts directory
  defp fs_os(%__MODULE__{workbench_id: wid} = codemode) do
    case Filesystem.enabled?(wid) do
      true -> [os: Filesystem.os(wid, file_access(codemode)), cwd: Filesystem.root()]
      false -> []
    end
  end

  defp file_access(%__MODULE__{file_updates: updates, file_deletes: deletes}),
    do: [updates: updates != false, deletes: deletes == true]

  # the job's own limits, with updates narrowed by what the workbench allows at this run.  deletes are the job's own
  # choice, the workbench's setting only being the default jobs start from
  defp with_current_file_access(%__MODULE__{workbench_id: wid} = codemode) when is_binary(wid) do
    case Workbenches.get_workbench(wid) do
      %Workbench{modes: modes} ->
        %{codemode | file_updates: codemode.file_updates != false and WorkbenchJob.file_updates?(modes)}
      nil -> %{codemode | file_updates: false, file_deletes: false}
    end
  end
  defp with_current_file_access(codemode), do: codemode

  # overlay reads fall through to the host directory, so /scratch must not be backed by the shared tmp dir, which holds
  # git ssh keys, repo checkouts and chart caches from every project.  give each run its own empty briefly dir instead:
  # writes stay in the overlay's memory, so nothing lands in it.  the agent process reuses this tool for a whole job, so
  # remove it as soon as the run ends rather than waiting for briefly to reap it when the process exits
  defp with_scratch_dir(fun) do
    case Briefly.create(directory: true) do
      {:ok, dir} ->
        try do
          fun.(dir)
        after
          File.rm_rf(dir)
        end
      {:error, err} -> {:error, "Failed to create sandbox scratch directory: #{inspect(err)}"}
    end
  end

  defp mounts(scratch) do
    ExMonty.Mount.new!()
    |> ExMonty.Mount.add!("/scratch", scratch, :overlay)
  end

  EEx.function_from_file(
    :defp,
    :code_mode_prompt,
    Console.priv_filename(["prompts", "workbench", "codemode.md.eex"]),
    [:assigns]
  )
end
