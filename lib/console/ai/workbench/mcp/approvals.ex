defmodule Console.AI.Workbench.MCP.Approvals do
  @moduledoc """
  Console-owned approvals for the workbench MCP server's edit tools, and the durable path an approved call takes.

  An edit tool call creates a pending `WorkbenchMcpApproval` and asks a human for it over one of two channels:

    * a devbox thread (the caller's devbox token and `X-Devbox-Thread` header name it): a console-owned
      `mcp_approval` interaction on that thread.  Nothing goes through the agent, so neither its autonomy level, a
      hook, nor the agent itself can answer it.
    * any other MCP client: an MCP elicitation console sends itself, whose reply `ConsoleWeb.Plugs.WorkbenchMCP`
      intercepts before anubis sees it (anubis defers replies until the tool call returns, so it can't be waited on).
      The reply counts as the user's decision: the request came with the user's own credentials, not a devbox's.

  The approval page decides any approval, whatever its channel.  Only `decide/3` decides one, and only for a user who
  can write the workbench.

  Once approved, console runs the call itself (`Executor`), independent of the MCP request that asked for it, and
  records the outcome.  The call waits for that outcome for a while (`await_outcome/3`); a devbox call that gives up
  hands delivery to the thread instead, as a prompt that wakes the box, so an approval can be answered hours later.
  `delivered_at` is claimed by exactly one of the two, so an outcome is delivered once.
  """
  use Console.Services.Base
  import Ecto.Query, only: [where: 3]
  require Logger
  alias Console.Deployments.Policies
  alias Console.Devboxes.{AgentRuns, Threads}
  alias Console.Deployments.Agents
  alias Console.Schema.AgentRun
  alias Console.AI.Workbench.MCP.Approvals.Executor
  alias Console.Schema.{DevboxInstance, DevboxInstanceSession, User, Workbench, WorkbenchMcpApproval}

  # an MCP client with no thread to wake can only be answered while it waits
  @ttl :timer.minutes(10)
  # a devbox thread can be answered whenever its user gets back to it
  @devbox_ttl :timer.hours(72)
  # how long an outcome waits for a live MCP call to take it before it goes to the thread instead
  @handoff :timer.seconds(10)
  defp handoff_delay(), do: Console.conf(:mcp_approval_handoff, @handoff)
  # an approved call that hasn't recorded an outcome by now was cut off (a pod exec runs for up to 30 minutes)
  @interrupted :timer.minutes(45)
  # thread deliveries the sweep retries, once a minute, before giving up
  @max_delivery_attempts 30

  @url_pattern ~r"/workbenches/[0-9a-fA-F-]{36}/mcp-approvals/([0-9a-fA-F-]{36})"
  @elicitation_prefix "plural-approval:"

  @type error :: Console.error

  @spec get!(binary) :: WorkbenchMcpApproval.t
  def get!(id), do: Repo.get!(WorkbenchMcpApproval, id)

  @spec get(binary) :: WorkbenchMcpApproval.t | nil
  def get(id), do: Repo.get(WorkbenchMcpApproval, id)

  @doc "How long an approval stays pending: days on a devbox thread, otherwise only as long as an MCP client waits."
  @spec ttl(WorkbenchMcpApproval.t | map) :: non_neg_integer
  def ttl(%{session_id: sid}) when is_binary(sid), do: @devbox_ttl
  def ttl(_), do: @ttl

  @doc "Creates a pending approval for a tool call by `user` on `bench`."
  @spec create(map, Workbench.t, User.t) :: {:ok, WorkbenchMcpApproval.t} | error
  def create(attrs, %Workbench{id: workbench_id}, %User{id: user_id}) do
    %WorkbenchMcpApproval{}
    |> WorkbenchMcpApproval.changeset(Map.merge(attrs, %{
      workbench_id: workbench_id,
      user_id: user_id,
      expires_at: DateTime.add(DateTime.utc_now(), ttl(attrs), :millisecond)
    }))
    |> Repo.insert()
  end

  @doc "The console page where an approval is decided."
  @spec url(WorkbenchMcpApproval.t) :: binary
  def url(%WorkbenchMcpApproval{id: id, workbench_id: workbench_id}),
    do: Console.url("/workbenches/#{workbench_id}/mcp-approvals/#{id}")

  @doc "The approval id linked from text, if it links one of ours."
  @spec id_from_text(binary | nil) :: binary | nil
  def id_from_text(text) when is_binary(text) do
    with [_, id] <- Regex.run(@url_pattern, text),
         {:ok, id} <- Ecto.UUID.cast(id) do
      id
    else
      _ -> nil
    end
  end
  def id_from_text(_), do: nil

  @doc """
  Raises the approval with a human: a console-owned interaction on its devbox thread, or `elicit`, which sends an MCP
  elicitation to the calling client.  The page works either way, so a failure to raise it is only logged.
  """
  @spec request(WorkbenchMcpApproval.t, binary, (WorkbenchMcpApproval.t, binary, map -> term) | nil) :: :ok
  def request(%WorkbenchMcpApproval{session_id: session_id} = approval, summary, _elicit) when is_binary(session_id) do
    case Threads.raise_mcp_approval(approval, summary) do
      {:ok, _} -> :ok
      err -> Logger.warning("couldn't raise mcp approval #{approval.id} on its thread: #{inspect(err)}")
    end
  end
  def request(%WorkbenchMcpApproval{} = approval, summary, elicit) when is_function(elicit, 3) do
    {message, schema} = elicitation(approval, summary)
    case elicit.(approval, message, schema) do
      :ok -> :ok
      err -> Logger.warning("couldn't send the elicitation for mcp approval #{approval.id}: #{inspect(err)}")
    end
  end
  def request(_, _, _), do: :ok

  @doc """
  The `{message, requested_schema}` of the elicitation asking for an approval.  The schema has a required field,
  since some clients turn a field-less form into a plain permission prompt.
  """
  @spec elicitation(WorkbenchMcpApproval.t, binary) :: {binary, map}
  def elicitation(%WorkbenchMcpApproval{} = approval, summary) do
    message = """
    Plural needs your approval to run #{approval.tool}.

    #{summary}

    You can also review it in Plural: #{url(approval)}
    """

    schema = %{
      "type" => "object",
      "properties" => %{
        "approve" => %{"type" => "boolean", "title" => "Approve", "description" => "Run #{approval.tool}"}
      },
      "required" => ["approve"]
    }

    {String.trim(message), schema}
  end

  @doc "The JSON-RPC id an approval's elicitation goes out under, so its reply can be routed back to it."
  @spec elicitation_id(WorkbenchMcpApproval.t) :: binary
  def elicitation_id(%WorkbenchMcpApproval{id: id}), do: @elicitation_prefix <> id

  @doc "The approval a JSON-RPC response answers, if it's a reply to one of our elicitations."
  @spec from_elicitation_id(term) :: binary | nil
  def from_elicitation_id(@elicitation_prefix <> id) do
    case Ecto.UUID.cast(id) do
      {:ok, id} -> id
      _ -> nil
    end
  end
  def from_elicitation_id(_), do: nil

  @doc """
  Decides an approval from a client's reply to its elicitation.  Only replies from the MCP session that asked, as the
  user it asked for, count, and never for devbox approvals, whose replies would come from the agent.  An accepted
  `approve: true` approves; anything else denies.
  """
  @spec elicitation_reply(binary, map, User.t, binary | nil) :: {:ok, WorkbenchMcpApproval.t} | error
  def elicitation_reply(id, reply, %User{id: user_id} = user, mcp_session_id) do
    case get(id) do
      %WorkbenchMcpApproval{session_id: nil, instance_id: nil, user_id: ^user_id, mcp_session_id: ^mcp_session_id}
          when is_binary(mcp_session_id) ->
        decide(id, reply_decision(reply), user)
      _ -> {:error, "not a reply to an elicitation this session asked for"}
    end
  end

  defp reply_decision(%{"result" => %{"action" => "accept", "content" => %{"approve" => true}}}), do: :approved
  defp reply_decision(_), do: :denied

  @doc """
  Decides an approval from a stateless (2026-07-28) client's answer to the input request that asked for it, carried on
  its retry of the call (an `ElicitResult`).  Only approvals raised for a stateless call, as `user`, count: never a
  devbox's, nor one an MCP session asked for.  One decided meanwhile, on its page or by an earlier retry, is returned
  as it is.  An accepted `approve: true` approves; anything else denies.
  """
  @spec input_reply(binary, map, User.t) :: {:ok, WorkbenchMcpApproval.t} | error
  def input_reply(id, reply, %User{id: user_id} = user) do
    case get(id) do
      %WorkbenchMcpApproval{session_id: nil, instance_id: nil, mcp_session_id: nil, user_id: ^user_id, status: :pending} ->
        # decided under its lock: one decided between this read and the lock (on its page, or by a racing retry) is
        # taken as it was decided, so this call still waits for its outcome
        with {:error, _} = err <- decide(id, input_decision(reply), user) do
          case get(id) do
            %WorkbenchMcpApproval{status: status} = approval when status != :pending -> {:ok, approval}
            _ -> err
          end
        end
      %WorkbenchMcpApproval{session_id: nil, instance_id: nil, mcp_session_id: nil, user_id: ^user_id} = approval ->
        {:ok, approval}
      _ -> {:error, "not an approval this call asked for"}
    end
  end

  defp input_decision(%{"action" => "accept", "content" => %{"approve" => true}}), do: :approved
  defp input_decision(_), do: :denied

  @doc "Approves a pending approval as `user`."
  @spec approve(binary, User.t) :: {:ok, WorkbenchMcpApproval.t} | error
  def approve(id, %User{} = user), do: decide(id, :approved, user)

  @doc "Denies a pending approval as `user`."
  @spec deny(binary, User.t) :: {:ok, WorkbenchMcpApproval.t} | error
  def deny(id, %User{} = user), do: decide(id, :denied, user)

  @doc """
  Decides a pending approval as `user`, who must be able to write its workbench.  An approved call starts running;
  any other decision is the call's outcome.
  """
  @spec decide(binary, :approved | :denied, User.t) :: {:ok, WorkbenchMcpApproval.t} | error
  def decide(id, status, %User{} = user) when status in ~w(approved denied)a do
    start_transaction()
    |> add_operation(:approval, fn _ -> pending(lock!(id)) end)
    |> add_operation(:allowed, fn %{approval: approval} -> allow(approval, user) end)
    |> add_operation(:decide, fn %{approval: approval} ->
      approval
      |> WorkbenchMcpApproval.decision_changeset(%{status: status, approver_id: user.id, decided_at: DateTime.utc_now()})
      |> Repo.update()
    end)
    |> execute(extract: :decide)
    |> when_ok(&decided/1)
  end

  defp decided(%WorkbenchMcpApproval{status: status} = approval) do
    Threads.settle_mcp_approval(approval)
    publish(approval, {:decided, status})
    case status do
      :approved -> Executor.start(approval)
      _ -> outcome_ready(approval)
    end
    approval
  end

  @doc """
  Whether `user` may see or decide an approval: anyone who can write its workbench.
  """
  @spec allow(WorkbenchMcpApproval.t, User.t) :: {:ok, WorkbenchMcpApproval.t} | error
  def allow(%WorkbenchMcpApproval{} = approval, %User{} = user) do
    %{workbench: bench} = approval = Repo.preload(approval, [:workbench])
    case Policies.allow(bench, user, :write) do
      {:ok, _} -> {:ok, approval}
      _ -> {:error, "forbidden"}
    end
  end

  @doc "Records an approved call's outcome, once `Executor` has run it, and starts delivering it."
  @spec record_outcome(WorkbenchMcpApproval.t, {:ok, binary} | {:error, binary}) :: {:ok, WorkbenchMcpApproval.t} | error
  def record_outcome(%WorkbenchMcpApproval{id: id}, outcome) do
    attrs = case outcome do
      {:ok, result} -> %{result: result}
      {:error, error} -> %{error: error}
    end

    get!(id)
    |> WorkbenchMcpApproval.outcome_changeset(Map.put(attrs, :executed_at, DateTime.utc_now()))
    |> Repo.update()
    |> when_ok(fn approval ->
      outcome_ready(approval)
      approval
    end)
  end

  @doc "Streams a chunk of a running call's output to the MCP call waiting on it, if any."
  @spec stream(WorkbenchMcpApproval.t, binary, non_neg_integer) :: :ok
  def stream(%WorkbenchMcpApproval{} = approval, chunk, seq), do: publish(approval, {:chunk, chunk, seq})

  # the waiting MCP call takes the outcome if it's still there; otherwise the thread gets it.  without a thread the
  # outcome just stays on the approval
  # an expiry isn't worth waking a box for: the agent was told up front that an expired approval sends nothing
  defp outcome_ready(%WorkbenchMcpApproval{status: :expired} = approval), do: publish(approval, :outcome)
  defp outcome_ready(%WorkbenchMcpApproval{session_id: sid} = approval) when is_binary(sid) do
    publish(approval, :outcome)
    Task.Supervisor.start_child(Console.AI.TaskSupervisor, fn ->
      if approval.delivery == :inline, do: Process.sleep(handoff_delay())
      handoff(approval.id)
    end)
  end
  defp outcome_ready(approval), do: publish(approval, :outcome)

  @doc """
  Waits on an approval for the MCP call that asked for it, streaming a running call's output through `on_chunk`.
  Returns the outcome if it arrives within `window`.  Past it, a devbox call hands the outcome to the thread and
  returns `{:pending, message}`; any other call expires an undecided approval, since no one else could deliver it,
  and keeps waiting for a decided one to finish.
  """
  @spec await_outcome(WorkbenchMcpApproval.t, non_neg_integer, (binary, non_neg_integer -> term) | nil) ::
    {:ok, binary} | {:error, binary} | {:pending, binary}
  def await_outcome(%WorkbenchMcpApproval{id: id}, window, on_chunk \\ nil) do
    :ok = Phoenix.PubSub.subscribe(Console.PubSub, topic(id))
    deadline = System.monotonic_time(:millisecond) + window
    try do
      approval = get!(id)
      if outcome?(approval), do: take(id), else: wait(approval, deadline, on_chunk)
    after
      Phoenix.PubSub.unsubscribe(Console.PubSub, topic(id))
    end
  end

  defp wait(%WorkbenchMcpApproval{id: id} = approval, deadline, on_chunk) do
    remaining = max(deadline - System.monotonic_time(:millisecond), 0)
    receive do
      {:workbench_mcp_approval, ^id, :outcome} -> take(id)
      {:workbench_mcp_approval, ^id, {:chunk, chunk, seq}} ->
        if is_function(on_chunk, 2), do: on_chunk.(chunk, seq)
        wait(approval, deadline, on_chunk)
      {:workbench_mcp_approval, ^id, _} -> wait(approval, deadline, on_chunk)
    after
      min(remaining, heartbeat()) ->
        if remaining <= heartbeat() do
          give_up(approval, on_chunk)
        else
          beat(on_chunk)
          wait(approval, deadline, on_chunk)
        end
    end
  end

  # a held call reports progress now and then, so agents that abort a call gone quiet (claude after 5 minutes) keep
  # waiting for the approval and the run after it
  @heartbeat :timer.seconds(60)
  defp heartbeat(), do: Console.conf(:mcp_approval_heartbeat, @heartbeat)

  defp beat(on_chunk) when is_function(on_chunk, 2), do: on_chunk.("Waiting on approval in Plural", nil)
  defp beat(_), do: :ok

  # a devbox call stops waiting and leaves the outcome to the thread
  defp give_up(%WorkbenchMcpApproval{id: id, session_id: session_id}, _) when is_binary(session_id) do
    start_transaction()
    |> add_operation(:approval, fn _ -> {:ok, lock!(id)} end)
    |> add_operation(:async, fn
      %{approval: %WorkbenchMcpApproval{delivered_at: nil} = approval} ->
        approval
        |> WorkbenchMcpApproval.delivery_changeset(%{delivery: :async})
        |> Repo.update()
      %{approval: approval} -> {:ok, approval}
    end)
    |> execute(extract: :async)
    |> case do
      {:ok, %WorkbenchMcpApproval{delivered_at: nil} = approval} ->
        # an outcome that landed while switching over has nobody left to hand it off
        if outcome?(approval), do: handoff(approval.id)
        {:pending, pending_message(approval)}
      {:ok, approval} -> {:pending, pending_message(approval)}
      {:error, _} = err -> err
    end
  end
  defp give_up(%WorkbenchMcpApproval{id: id} = approval, on_chunk) do
    case expire(id) do
      {:ok, %WorkbenchMcpApproval{} = approval} ->
        if outcome?(approval), do: take(id), else: wait(approval, System.monotonic_time(:millisecond) + @interrupted, on_chunk)
      _ -> wait(approval, System.monotonic_time(:millisecond) + @interrupted, on_chunk)
    end
  end

  # the waiting call claims the outcome, unless the thread already has it
  defp take(id) do
    start_transaction()
    |> add_operation(:approval, fn _ -> {:ok, lock!(id)} end)
    |> add_operation(:claim, fn
      %{approval: %WorkbenchMcpApproval{delivery: :inline, delivered_at: nil} = approval} ->
        approval
        |> WorkbenchMcpApproval.delivery_changeset(%{delivered_at: DateTime.utc_now()})
        |> Repo.update()
        |> when_ok(& {:claimed, &1})
      %{approval: approval} -> {:ok, {:taken, approval}}
    end)
    |> execute(extract: :claim)
    |> case do
      {:ok, {:claimed, approval}} -> outcome(approval)
      # without a thread nothing else delivers it: a call taking it again (a stateless client retrying after it lost the
      # first reply, or two retries racing) gets the outcome itself, it doesn't run anything twice
      {:ok, {:taken, %WorkbenchMcpApproval{session_id: nil} = approval}} -> outcome(approval)
      {:ok, {:taken, approval}} -> {:pending, pending_message(approval)}
      {:error, err} -> {:error, inspect(err)}
    end
  end

  # delivers an outcome no MCP call took to the approval's thread.  One without a thread stays on the approval.  This
  # runs a moment after the outcome, in the background, so the approval may be gone by then (eg its workbench was
  # deleted): there's nothing left to deliver
  defp handoff(id) do
    start_transaction()
    |> add_operation(:approval, fn _ ->
      case WorkbenchMcpApproval.with_lock() |> Repo.get(id) do
        %WorkbenchMcpApproval{} = approval -> {:ok, approval}
        nil -> {:error, :gone}
      end
    end)
    |> add_operation(:async, fn
      %{approval: %WorkbenchMcpApproval{delivered_at: nil, session_id: sid} = approval} when is_binary(sid) ->
        approval
        |> WorkbenchMcpApproval.delivery_changeset(%{delivery: :async})
        |> Repo.update()
      %{approval: approval} -> {:ok, approval}
    end)
    |> execute(extract: :async)
    |> case do
      {:ok, %WorkbenchMcpApproval{delivery: :async, delivered_at: nil} = approval} ->
        if deliverable?(approval), do: deliver(approval), else: {:ok, approval}
      {:error, :gone} -> {:ok, nil}
      res -> res
    end
  end

  # the box dedupes prompts by id, so a delivery retried after a crash isn't taken twice.  a thread that's closed or a
  # box that's ended will never take it, so those stop the retries at once; anything else is retried by the sweep up
  # to @max_delivery_attempts times
  defp deliver(%WorkbenchMcpApproval{} = approval) do
    %{user: user} = approval = Repo.preload(approval, [:user, :approver])
    with {:ok, thread} <- reachable_thread(approval.session_id),
         {:ok, delivered} <- deliver_to_thread(AgentRuns.run_for_thread(thread.id), approval, thread, user) do
      {:ok, delivered}
    else
      {:gone, reason} -> delivery_failed(approval, reason, @max_delivery_attempts)
      err -> delivery_failed(approval, error_message(err), approval.delivery_attempts + 1)
    end
  end

  defp deliver_to_thread(nil, approval, thread, user) do
    with {:ok, _} <- Threads.send_prompt(thread.id, outcome_prompt(approval), user, [], prompt_id: outcome_prompt_id(approval)),
      do: mark_delivered(approval)
  end

  # A managed thread has a harness queue. Committing its prompt and acknowledgment together avoids
  # running outside the harness lifecycle or enqueueing the same tool outcome twice after a crash.
  defp deliver_to_thread(%AgentRun{id: run_id}, approval, thread, user) do
    start_transaction()
    |> add_operation(:approval, fn _ -> {:ok, lock!(approval.id)} end)
    |> add_operation(:deliver, fn
      %{approval: %{delivered_at: at} = saved} when not is_nil(at) -> {:ok, saved}
      %{approval: saved} ->
        case Repo.get!(AgentRun.with_lock(), run_id) do
          %AgentRun{status: status} when status in [:cancelled, :failed] -> {:error, {:gone, "the agent run has ended"}}
          run ->
            with {:ok, _} <- Threads.fetch_thread(thread.id, user),
                 {:ok, _} <- Agents.create_prompt(outcome_prompt(approval), run.id, user),
              do: mark_delivered(saved)
        end
    end)
    |> execute(extract: :deliver)
    |> case do
      {:error, {:gone, _} = gone} -> gone
      res -> res
    end
  end

  defp mark_delivered(approval) do
    approval
    |> WorkbenchMcpApproval.delivery_changeset(%{delivered_at: DateTime.utc_now(), delivery_error: nil})
    |> Repo.update()
  end

  defp delivery_failed(%WorkbenchMcpApproval{id: id}, reason, attempts) do
    Logger.warning("couldn't deliver mcp approval #{id} to its thread (attempt #{attempts}): #{reason}")
    get!(id)
    |> WorkbenchMcpApproval.delivery_changeset(%{delivery_attempts: min(attempts, @max_delivery_attempts), delivery_error: reason})
    |> Repo.update()
    {:error, reason}
  end

  defp error_message({:error, msg}) when is_binary(msg), do: msg
  defp error_message({:error, err}), do: inspect(err)
  defp error_message(err), do: inspect(err)

  # the root thread a prompt can reach, unless it or its box is gone for good
  defp reachable_thread(id) do
    with {:ok, %DevboxInstanceSession{status: status} = thread} when status in ~w(active waiting)a <- root_thread(id),
         %DevboxInstanceSession{instance: %DevboxInstance{status: inst_status}} <- Repo.preload(thread, [:instance]),
         false <- DevboxInstance.terminal?(inst_status) do
      {:ok, thread}
    else
      {:ok, %DevboxInstanceSession{status: status}} -> {:gone, "the thread is #{status}"}
      true -> {:gone, "the devbox instance has ended"}
      {:error, msg} -> {:gone, msg}
      _ -> {:gone, "the thread's devbox instance is gone"}
    end
  end

  defp root_thread(id) do
    case Repo.get(DevboxInstanceSession, id) do
      %DevboxInstanceSession{kind: :thread} = thread -> {:ok, thread}
      %DevboxInstanceSession{parent_id: parent} when is_binary(parent) -> root_thread(parent)
      _ -> {:error, "the approval's thread is gone"}
    end
  end

  @doc """
  Expires approvals past their deadline (silently: an expiry isn't delivered), records approved calls that never
  finished as failed, and retries outcomes that haven't reached their thread, a bounded number of times.
  """
  @spec sweep() :: :ok
  def sweep() do
    WorkbenchMcpApproval.expired()
    |> Repo.all()
    |> Enum.each(&expire(&1.id))

    interrupted = DateTime.add(DateTime.utc_now(), -@interrupted, :millisecond)
    WorkbenchMcpApproval
    |> where([a], a.status == ^:approved and is_nil(a.executed_at) and a.decided_at < ^interrupted)
    |> Repo.all()
    |> Enum.each(&record_outcome(&1, {:error, "the call was interrupted before it finished, it may or may not have run"}))

    stale = DateTime.add(DateTime.utc_now(), -handoff_delay() * 3, :millisecond)
    WorkbenchMcpApproval
    |> where([a], is_nil(a.delivered_at) and not is_nil(a.session_id) and a.updated_at < ^stale)
    |> where([a], a.delivery_attempts < ^@max_delivery_attempts)
    |> where([a], a.status == ^:denied or (a.status == ^:approved and not is_nil(a.executed_at)))
    |> Repo.all()
    |> Enum.each(&handoff(&1.id))
  end

  defp expire(id) do
    start_transaction()
    |> add_operation(:approval, fn _ -> {:ok, lock!(id)} end)
    |> add_operation(:decide, fn
      %{approval: %WorkbenchMcpApproval{status: :pending} = approval} ->
        approval
        |> WorkbenchMcpApproval.decision_changeset(%{status: :expired, decided_at: DateTime.utc_now()})
        |> Repo.update()
        |> when_ok(& {:expired, &1})
      %{approval: approval} -> {:ok, {:unchanged, approval}}
    end)
    |> execute(extract: :decide)
    |> case do
      {:ok, {:expired, approval}} -> {:ok, decided(approval)}
      {:ok, {:unchanged, approval}} -> {:ok, approval}
      err -> err
    end
  end

  defp lock!(id), do: WorkbenchMcpApproval.with_lock() |> Repo.get!(id)

  defp pending(%WorkbenchMcpApproval{status: :pending, expires_at: expires_at} = approval) do
    case DateTime.compare(expires_at, DateTime.utc_now()) do
      :gt -> {:ok, approval}
      _ -> {:error, "this approval has expired"}
    end
  end
  defp pending(%WorkbenchMcpApproval{status: status}), do: {:error, "this approval was already #{status}"}

  # an outcome the thread should hear about: anything but an expiry
  defp deliverable?(%WorkbenchMcpApproval{status: :expired}), do: false
  defp deliverable?(approval), do: outcome?(approval)

  defp outcome?(%WorkbenchMcpApproval{status: status}) when status in ~w(denied expired)a, do: true
  defp outcome?(%WorkbenchMcpApproval{executed_at: %DateTime{}}), do: true
  defp outcome?(_), do: false

  defp outcome(%WorkbenchMcpApproval{status: :approved, error: error}) when is_binary(error), do: {:error, error}
  defp outcome(%WorkbenchMcpApproval{status: :approved, result: result}), do: {:ok, result || ""}
  defp outcome(%WorkbenchMcpApproval{status: :denied}), do: {:error, "the user denied this action, so it was not run"}
  defp outcome(%WorkbenchMcpApproval{}), do: {:error, "this action was not approved in time, so it was not run"}

  defp pending_message(%WorkbenchMcpApproval{} = approval) do
    """
    This action is waiting for the user's approval in Plural (#{url(approval)}) and hasn't run yet.  Once the user \
    decides, Plural runs it and sends the outcome to this thread as a new message, so don't call it again: end your \
    turn or carry on with other work.  If nobody decides within #{div(ttl(approval), :timer.hours(1))} hours it \
    expires without running, and no message is sent.
    """
    |> String.trim()
  end

  defp outcome_prompt(%WorkbenchMcpApproval{tool: tool, status: :approved, error: error} = approval) when is_binary(error),
    do: "Your #{tool} call was approved by #{approver(approval)} but failed: #{error}"
  defp outcome_prompt(%WorkbenchMcpApproval{tool: tool, status: :approved, result: result} = approval),
    do: "Your #{tool} call was approved by #{approver(approval)} and ran. Its result:\n\n#{result}"
  defp outcome_prompt(%WorkbenchMcpApproval{tool: tool, status: :denied} = approval),
    do: "Your #{tool} call was denied by #{approver(approval)}, so it was not run."
  defp outcome_prompt(%WorkbenchMcpApproval{tool: tool}),
    do: "Your #{tool} call was not approved in time, so it was not run."

  @doc """
  The prompt id an outcome is delivered to its thread under.  The box dedupes prompts by id, and clients recognize the
  prefix and leave the prompt out of the thread's history and queue: the approval's card already shows the outcome.
  """
  @spec outcome_prompt_id(WorkbenchMcpApproval.t) :: binary
  def outcome_prompt_id(%WorkbenchMcpApproval{id: id}), do: "mcp-approval:#{id}"

  defp approver(%WorkbenchMcpApproval{approver: %User{name: name}}) when is_binary(name), do: name
  defp approver(_), do: "the user"

  defp publish(%WorkbenchMcpApproval{id: id}, event),
    do: Phoenix.PubSub.broadcast(Console.PubSub, topic(id), {:workbench_mcp_approval, id, event})

  defp topic(id), do: "workbench_mcp_approval:#{id}"
end
