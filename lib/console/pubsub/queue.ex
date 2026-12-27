defmodule Console.PubSub.Queue do
  @moduledoc """
  One consumer's events, waiting for it to ask for them (see `Console.PubSub.Broadcaster`).

  It holds at most `max` events (`:pubsub_max_queue`), and drops its oldest to take a new one past that: a consumer
  that stalls or falls behind sheds its own backlog rather than holding it in memory until the node runs out, and
  never holds back any other consumer's events.

  The bound holds for events still on their way, too: `push/2` drops an event, in the caller, while the queue's
  mailbox already holds `max` of them, so a burst of publishers can't pile them up there faster than the queue takes
  them in.  Drops either way are counted (on a `:counters` ref kept in `:persistent_term`, written once per queue
  name), logged and reported (`stats/1`).
  """
  use GenStage
  require Logger

  @default_max 5_000

  def start_link(opts), do: GenStage.start_link(__MODULE__, opts, Console.idle_opts(name: Keyword.fetch!(opts, :name)))

  @doc "Queues `event` on the named queue, a no-op if it isn't running, and a drop if its mailbox is full"
  @spec push(atom, term) :: :ok
  def push(name, event) do
    with pid when is_pid(pid) <- Process.whereis(name),
         {max, drops} <- :persistent_term.get({__MODULE__, name}, nil),
         {:message_queue_len, len} <- Process.info(pid, :message_queue_len) do
      case len >= max do
        true -> dropped(name, max, drops)
        false -> GenStage.cast(pid, {:push, event})
      end
    end
    :ok
  end

  @doc """
  How many events a queue holds (queued or still in its mailbox) and has dropped, nil if it isn't running or doesn't
  answer
  """
  @spec stats(atom) :: %{length: non_neg_integer, dropped: non_neg_integer} | nil
  def stats(name) do
    GenStage.call(name, :stats, 1_000)
  catch
    :exit, _ -> nil
  end

  @impl true
  def init(opts) do
    name = Keyword.fetch!(opts, :name)
    max = Keyword.get(opts, :max) || Application.get_env(:console, :pubsub_max_queue, @default_max)
    {:producer, %{name: name, queue: :queue.new(), length: 0, demand: 0, max: max, drops: drops(name, max)}}
  end

  @impl true
  def handle_cast({:push, event}, state), do: state |> enqueue(event) |> dispatch([])

  @impl true
  def handle_demand(demand, state), do: dispatch(%{state | demand: state.demand + demand}, [])

  @impl true
  def handle_call(:stats, _, state) do
    {:message_queue_len, waiting} = Process.info(self(), :message_queue_len)
    {:reply, %{length: state.length + waiting, dropped: :counters.get(state.drops, 1)}, [], state}
  end

  # a restarted queue keeps its name's counter, so it isn't put again: replacing a persistent term costs every
  # process on the node a scan for it
  defp drops(name, max) do
    key = {__MODULE__, name}
    case :persistent_term.get(key, nil) do
      {^max, drops} -> drops
      _ ->
        drops = :counters.new(1, [:write_concurrency])
        :persistent_term.put(key, {max, drops})
        drops
    end
  end

  defp dropped(name, max, drops) do
    :counters.add(drops, 1, 1)
    case :counters.get(drops, 1) do
      n when n == 1 or rem(n, 1_000) == 0 ->
        Logger.warning("pubsub queue #{inspect(name)} is full at #{max} events, dropped #{n} so far")
      _ -> :ok
    end
  end

  defp enqueue(%{length: len, max: max} = state, event) when len >= max do
    {_, queue} = :queue.out(state.queue)
    dropped(state.name, max, state.drops)
    %{state | queue: :queue.in(event, queue)}
  end
  defp enqueue(state, event), do: %{state | queue: :queue.in(event, state.queue), length: state.length + 1}

  defp dispatch(%{demand: 0} = state, events), do: {:noreply, Enum.reverse(events), state}
  defp dispatch(%{length: 0} = state, events), do: {:noreply, Enum.reverse(events), state}
  defp dispatch(state, events) do
    {{:value, event}, queue} = :queue.out(state.queue)
    dispatch(%{state | queue: queue, length: state.length - 1, demand: state.demand - 1}, [event | events])
  end
end
