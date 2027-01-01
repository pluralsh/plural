defmodule Console.AI.Tools.Workbench.Codemode do
  @moduledoc """
  Runs python the agent writes, with every tool that returns machine readable output mounted as a function.

  Agents get one sandbox tool in place of the tools mounted in it (see `mount/3`).  A script calls them as
  `tools.<name>(...)` and only what it returns reaches the model, so large results can be filtered and joined in code.
  Tool schemas stay out of the description: a script finds them with `search`, see `Codemode.Catalog`.
  """
  use Console.AI.Tools.Workbench.Base
  import Console.GraphQl.Helpers, only: [resolve_changeset: 1]
  alias Console.AI.Tools.Workbench.Codemode.Catalog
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
  @default_results 5
  # the charts, logs and traces tools attach for the ui, and how many of each a run passes on
  @attributes [series: 50, logs: 500, traces: 500]
  @max_attribute_calls 50
  @guidance Console.priv_file!("prompts/workbench/codemode_guidance.md")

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

  @doc """
  Moves the structured tools in a toolset (see `Console.AI.Tool.structured?/1`) into a sandbox, leaving the rest for the
  agent to call directly.  The sandbox is added even if nothing is mounted in it, as it's also how agents compute things
  and reach the workbench filesystem.
  """
  @spec mount([term], WorkbenchJob.t, [term]) :: [term]
  def mount(tools, %WorkbenchJob{} = job, policies) do
    {structured, direct} = Enum.split_with(tools, &Tool.structured?/1)
    [new(job, tools: structured, policies: policies || []) | direct]
  end

  @doc "The names an agent can reach through a tool: its own, and those of anything mounted in it"
  @spec tool_names(term) :: [binary]
  def tool_names(%__MODULE__{tools: tools} = codemode), do: [name(codemode) | Enum.map(tools || [], &Tool.name/1)]
  def tool_names(tool), do: [Tool.name(tool)]

  @doc "What an agent's system prompt should say about tools it may only have through the sandbox"
  @spec guidance() :: binary
  def guidance(), do: @guidance

  # a running job's modes were capped by its workbench when it was created or last prompted.  if the workbench has been
  # restricted since, honor that from the next sandbox call rather than the next message
  defp workbench_allows?(%WorkbenchJob{workbench: %Workbench{modes: modes}}, allowed?), do: allowed?.(modes)
  defp workbench_allows?(_, _), do: true

  defp max_memory(%WorkbenchJob{workbench: %Workbench{} = workbench}), do: Workbench.sandbox_memory(workbench)
  defp max_memory(_), do: Workbench.sandbox_memory(nil)

  def name(_), do: "python_sandbox"
  def description(%__MODULE__{tools: tools, workbench_id: wid} = codemode) do
    code_mode_prompt(
      groups: Catalog.new(tools) |> Catalog.summary(),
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
      run_sandbox(codemode, python, Catalog.new(tools), policies, mounts(scratch))
    end)
  end

  defp run_sandbox(codemode, python, catalog, policies, mounts) do
    collector = {self(), make_ref(), :counters.new(1, [])}
    funcs = build_funcs(catalog, policies, collector)
    module = tools_module(funcs)

    SandboxPool.run(fn ->
      ExMonty.Sandbox.run(
        python,
        [
          inputs: %{"tools" => module},
          # also callable without `tools.`, since models often leave it off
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
        ] ++ sandbox_os(codemode, module)
      )
    end, @max_wait_ms)
    |> case do
      {:ok, result, stdo} ->
        Output.json(
          %{result: ExMonty.Elixirable.to_elixir(result), stdout: stdo},
          "return fewer fields or summarize the result",
          @max_output_bytes
        )
        |> attach(collect(collector))

      {:error, :busy} ->
        {:error, "The python sandbox is at capacity, try again shortly or proceed without it"}

      {:error, err} ->
        collect(collector)
        {:error, "Failed to execute Python code: #{inspect(explain(err))}"}
    end
  end

  defp build_funcs(catalog, policies, collector) do
    # callbacks run in processes of their own, which don't have the actor and job tools and policies read from this one
    ctx = Tool.context()

    Map.new(catalog, fn %{tool: tool, function: function} ->
      {function, fn args, kwargs ->
        Tool.restore(ctx)
        Output.untruncated(fn -> exec_tool(arguments(args, kwargs), tool, policies, collector) end)
      end}
    end)
    |> Map.put("search", fn args, kwargs -> search(catalog, args, kwargs) end)
  end

  # an object with a function per tool, so scripts can call `tools.<name>`.  monty suspends on a call to one of its fields
  # just as it does for a top level function
  defp tools_module(funcs),
    do: %ExMonty.Dataclass{name: "tools", fields: Map.new(funcs, fn {name, _} -> {name, {:function, name}} end)}

  defp search(catalog, args, kwargs) do
    case {args, kwargs} do
      {[], %{"query" => query}} -> {:ok, query, kwargs["limit"]}
      {[query], _} -> {:ok, query, kwargs["limit"]}
      {[query, limit], _} -> {:ok, query, limit}
      _ -> :error
    end
    |> case do
      {:ok, query, limit} when is_binary(query) and (is_integer(limit) or is_nil(limit)) ->
        {:ok, Catalog.search(catalog, query, limit || @default_results)}
      _ -> {:error, :type_error, "search takes a query string and an optional integer limit"}
    end
  end

  # monty takes a missing field for a method on the object, and its error says nothing of use to the model
  defp explain(%ExMonty.Exception{type: :attribute_error, message: "unknown receiver for method " <> name} = err),
    do: %{err | message: "there is no tool named #{name}, use search(\"...\") to find the right name"}
  defp explain(err), do: err

  defp attach({:ok, content}, attributes) when map_size(attributes) > 0, do: {:ok, Map.put(attributes, :content, content)}
  defp attach(result, _), do: result

  # tools hand over charts and logs for the ui alongside their content.  the model only sees what the script returns, but
  # pass them on so the sandbox call still shows the evidence behind it
  defp report(%{} = result, {pid, ref, calls}) do
    with attributes when map_size(attributes) > 0 <- Map.take(result, Keyword.keys(@attributes)) |> Map.filter(fn {_, v} -> is_list(v) end),
         true <- :counters.get(calls, 1) < @max_attribute_calls do
      :counters.add(calls, 1, 1)
      send(pid, {ref, attributes})
    end
  end
  defp report(_, _), do: :ok

  defp collect(collector, acc \\ %{})
  defp collect({_, ref, _} = collector, acc) do
    receive do
      {^ref, attributes} ->
        merged = Map.merge(acc, attributes, fn _, l, r -> l ++ r end)
        collect(collector, Map.new(merged, fn {key, vals} -> {key, Enum.take(vals, @attributes[key])} end))
    after
      0 -> acc
    end
  end

  defp arguments([], kwargs) when is_map(kwargs), do: {:ok, kwargs}

  defp arguments([arguments], kwargs) when is_map(arguments) and kwargs == %{},
    do: {:ok, arguments}

  defp arguments(_, _),
    do:
      {:error, :value_error, "tool arguments must be keyword arguments or a single dictionary"}

  defp exec_tool({:error, type, message}, _, _, _), do: {:error, type, message}

  defp exec_tool({:ok, args}, tool, policies, collector) do
    with {:ok, impl} <- Tool.policy(tool, args, policies),
         {:ok, parsed} <- Tool.validate(impl, args),
         {:ok, res} <- Tool.implement(impl, parsed),
         {:ok, value} <- decode(res) do
      report(res, collector)
      {:ok, value}
    else
      {:error, err} ->
        {:error, :value_error, "Failed to execute tool: #{Tool.name(tool)}: #{error_message(err)}"}
    end
  end

  # structured tools return json text, possibly wrapped with attributes for the ui, or the value itself.  several also
  # report problems, like a missing cluster, as plain text, which a script should get as an exception and not as data
  defp decode(%{content: content}) when is_binary(content), do: decode(content)
  defp decode(content) when is_binary(content) do
    case Jason.decode(content) do
      {:ok, value} -> {:ok, value}
      _ -> {:error, content}
    end
  end
  defp decode(value), do: {:ok, value}

  defp error_message(%Ecto.Changeset{} = cs), do: resolve_changeset(cs) |> Enum.join(", ")
  defp error_message(err) when is_binary(err), do: err
  defp error_message(err), do: inspect(err)

  defp fs_funcs(%__MODULE__{workbench_id: wid} = codemode) do
    case Filesystem.enabled?(wid) do
      true -> Filesystem.functions(wid, file_access(codemode))
      false -> %{}
    end
  end

  # relative paths resolve against the workbench root, and imports are answered from its scripts directory
  defp sandbox_os(%__MODULE__{workbench_id: wid} = codemode, module) do
    case Filesystem.enabled?(wid) do
      true -> [os: Filesystem.os(wid, file_access(codemode)) |> Map.update!(:import, &import_tools(&1, module)), cwd: Filesystem.root()]
      false -> [os: %{import: import_tools(fn _, _ -> :not_found end, module)}]
    end
  end

  # `import tools` works too, which modules saved in the workbench need, as they don't see the script's globals.  a
  # workbench's own module of that name wins
  defp import_tools(fallback, module) do
    fn
      ["tools" | _] = args, kwargs ->
        case fallback.(args, kwargs) do
          :not_found -> {:ok, module}
          found -> found
        end
      args, kwargs -> fallback.(args, kwargs)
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
