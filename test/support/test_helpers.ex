defmodule Console.TestHelpers do
  import Console.Factory
  alias Console.Schema.{Cluster, Service}
  alias Console.Deployments.Services

  @es_host Application.compile_env(:elasticsearch, :host)
  @es_index Application.compile_env(:elasticsearch, :index)

  def deployment_settings(args \\ []) do
    Console.Cache.flush()
    insert(:deployment_settings, args)
  end

  def es_settings(), do: %{host: @es_host, index: @es_index}

  def create_service(attrs, %Cluster{} = cluster, user), do: create_service(cluster, user, attrs)
  def create_service(%Cluster{id: id}, user, attrs), do: Services.create_service(Map.new(attrs), id, user)

  def update_service(attrs, %Service{id: id}, user), do: Services.update_service(attrs, id, user)

  def unordered_equal?(found, expected) do
    found    = MapSet.new(found)
    expected = MapSet.new(expected)
    MapSet.equal?(found, expected)
  end

  def ids_equal(found, expected) do
    found = MapSet.new(ids(found))
    expected = MapSet.new(ids(expected))

    MapSet.equal?(found, expected)
  end

  def by_ids(models) do
    Enum.into(models, %{}, & {id(&1), &1})
  end

  def ids(list) do
    Enum.map(list, &id/1)
  end

  def wait(query, valid, elapsed \\ 0)
  def wait(_, _, elapsed) when elapsed > 5_000, do: :error
  def wait(query, valid, elapsed) do
    res = query.()
    case valid.(res) do
      true -> {:ok, res}
      _ ->
        :timer.sleep(200)
        wait(query, valid, elapsed + 200)
    end
  end

  def id(%{id: id}), do: id
  def id(%{"id" => id}), do: id
  def id(id) when is_binary(id), do: id

  def refetch(%{__struct__: schema, id: id}), do: Console.Repo.get(schema, id)

  def update_record(model, attrs) do
    Ecto.Changeset.change(model, attrs)
    |> Console.Repo.update()
  end

  def run_query(query, variables, context \\ %{}),
    do: Absinthe.run(query, Console.GraphQl, variables: variables, context: context)

  @doc """
  Runs a function, and collects the table of each db query it makes, including those of tasks it starts, like dataloader's
  """
  def track_queries(fun) do
    {me, handler} = {self(), "track-queries-#{inspect(self())}"}
    table = :ets.new(:tracked_queries, [:public, :ordered_set])
    :telemetry.attach(handler, [:console, :repo, :query], fn _, _, %{source: source}, _ ->
      if me in [self() | Process.get(:"$callers", [])],
        do: :ets.insert(table, {System.unique_integer([:monotonic]), source})
    end, nil)

    try do
      {fun.(), :ets.tab2list(table) |> Enum.map(&elem(&1, 1))}
    after
      :telemetry.detach(handler)
      :ets.delete(table)
    end
  end

  def expect_reqllm_completion(fun) when is_function(fun, 2) do
    Mimic.expect(Console.AI.Provider, :reqllm_completion, fn context, opts ->
      opts = Keyword.put(opts, :preface, system_prompt(context))

      context
      |> legacy_history()
      |> fun.(opts)
      |> reqllm_response(context)
    end)
  end

  def log_line(log), do: %Console.Logs.Line{timestamp: Timex.now(), log: log}

  def from_connection(%{"edges" => edges}), do: Enum.map(edges, & &1["node"])

  defp reqllm_response({:ok, content}, context) when is_binary(content),
    do: response(context, ReqLLM.Context.assistant(content), :stop)

  defp reqllm_response({:ok, content, calls}, context)
       when is_binary(content) and is_list(calls) do
    tool_calls =
      Enum.map(calls, fn %Console.AI.Tool{id: id, name: name, arguments: arguments} ->
        ReqLLM.ToolCall.new(id || Ecto.UUID.generate(), name, Jason.encode!(arguments))
      end)

    response(context, ReqLLM.Context.assistant(content, tool_calls: tool_calls), :tool_calls)
  end

  defp reqllm_response(error, _context), do: error

  defp response(context, message, finish_reason) do
    response = %ReqLLM.Response{
      id: Ecto.UUID.generate(),
      model: "test:model",
      context: context,
      message: message,
      finish_reason: finish_reason,
      stream?: false
    }

    {:ok, ReqLLM.Context.merge_response(context, response)}
  end

  defp legacy_history(%ReqLLM.Context{messages: messages}) do
    Enum.flat_map(messages, fn
      %ReqLLM.Message{role: :system} = message -> [{:system, message_text(message)}]
      %ReqLLM.Message{role: :user} = message -> [{:user, message_text(message)}]
      %ReqLLM.Message{role: :assistant} = message ->
        case message_text(message) do
          "" -> []
          content -> [{:assistant, content}]
        end
      %ReqLLM.Message{role: :tool, tool_call_id: id, name: name} = message ->
        [{:tool, message_text(message), %{call_id: id, name: name, arguments: %{}}}]
    end)
  end

  defp system_prompt(%ReqLLM.Context{messages: messages}) do
    Enum.find_value(messages, fn
      %ReqLLM.Message{role: :system} = message -> message_text(message)
      _ -> nil
    end)
  end

  defp message_text(%ReqLLM.Message{content: content}) do
    Enum.map_join(content || [], "", fn
      %{type: :text, text: text} when is_binary(text) -> text
      _ -> ""
    end)
  end

  @drain_timeout 5_000
  @task_supervisors [Console.AI.TaskSupervisor, Console.Cron.TaskSupervisor, Console.Devboxes.TaskSupervisor]

  @doc """
  Waits for the background tasks a test started on the app's task supervisors to finish, killing any still running
  after a few seconds.  Call it before the test's sandbox owner stops: code like MCP approval handoffs fires work off
  to that supervisor by design, and a task outliving its test would otherwise hit the database after the sandbox is
  gone, failing in whichever test happens to be running.  Only `test`'s own tasks are touched (tasks record their
  callers), so async tests never wait on or kill each other's.
  """
  def drain_background_tasks(test, timeout \\ @drain_timeout) do
    deadline = System.monotonic_time(:millisecond) + timeout

    @task_supervisors
    |> Enum.flat_map(&Task.Supervisor.children/1)
    |> Enum.filter(&started_by?(&1, test))
    |> Enum.each(fn pid ->
      ref = Process.monitor(pid)
      receive do
        {:DOWN, ^ref, :process, _, _} -> :ok
      after
        max(deadline - System.monotonic_time(:millisecond), 0) ->
          Process.demonitor(ref, [:flush])
          Process.exit(pid, :kill)
      end
    end)
  end

  defp started_by?(pid, test) do
    case Process.info(pid, :dictionary) do
      {:dictionary, dict} -> test in List.wrap(dict[:"$callers"])
      _ -> false
    end
  end

  @doc "inserts a devbox-backed agent run bound to its instance, as `Console.Deployments.Agents.create_agent_run/3` does"
  def insert_devbox_run(attrs) do
    run = Console.Factory.insert(:agent_run, attrs)
    {:ok, run} = Console.Devboxes.AgentRuns.bind_instance(run)
    run
  end
end
