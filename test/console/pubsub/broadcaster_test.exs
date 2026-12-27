defmodule Console.PubSub.BroadcasterTest do
  use ExUnit.Case, async: false
  alias Console.PubSub
  alias Console.PubSub.{Broadcaster, Queue}

  describe "Console.PubSub.Queue" do
    test "it drops its oldest events past its bound, and hands the rest out on demand" do
      name = :"queue_#{System.unique_integer([:positive])}"
      start_supervised!({Queue, name: name, max: 3})

      # stats/1 is a call, so each push is in the queue (not waiting in its mailbox) before the next
      for i <- 1..5 do
        Queue.push(name, i)
        Queue.stats(name)
      end

      assert Queue.stats(name) == %{length: 3, dropped: 2}
      assert [{name, max_demand: 10}] |> GenStage.stream() |> Enum.take(3) == [3, 4, 5]
      assert Queue.stats(name) == %{length: 0, dropped: 2}
    end

    test "a push is dropped while the queue's mailbox already holds its bound" do
      name = :"queue_#{System.unique_integer([:positive])}"
      pid = start_supervised!({Queue, name: name, max: 3})

      # suspended, the queue takes nothing in, so every push waits in its mailbox
      :ok = :sys.suspend(pid)
      for i <- 1..5, do: Queue.push(name, i)
      assert {:message_queue_len, 3} = Process.info(pid, :message_queue_len)
      :ok = :sys.resume(pid)

      assert Queue.stats(name) == %{length: 3, dropped: 2}
      assert [{name, max_demand: 10}] |> GenStage.stream() |> Enum.take(3) == [1, 2, 3]
    end

    test "stats of a queue that isn't running are nil" do
      refute Queue.stats(:not_a_running_queue)
    end
  end

  describe "#notify/1" do
    setup do
      prior = Application.get_env(:console, :consumers)
      consumers = [PubSub.Consumers.Recurse, PubSub.Consumers.Rtc, Console.Pipelines.Supervisor]
      Application.put_env(:console, :consumers, consumers)
      on_exit(fn -> Application.put_env(:console, :consumers, prior) end)

      start_supervised!({Queue, name: PubSub.Consumers.Recurse.__pubsub_queue__()}, id: :recurse)
      start_supervised!({Queue, name: PubSub.Consumers.Rtc.__pubsub_queue__()}, id: :rtc)
      :ok
    end

    test "it queues an event only for the consumers that select it" do
      :ok = Broadcaster.notify(%PubSub.DevboxInstanceDeltaCreated{item: %{}})
      :ok = Broadcaster.notify(%PubSub.DevboxInstanceEnded{item: %{}})

      assert Queue.stats(PubSub.Consumers.Recurse.__pubsub_queue__()) == %{length: 1, dropped: 0}
      assert Queue.stats(PubSub.Consumers.Rtc.__pubsub_queue__()) == %{length: 0, dropped: 0}

      [event] = [{PubSub.Consumers.Recurse.__pubsub_queue__(), max_demand: 1}] |> GenStage.stream() |> Enum.take(1)
      assert %PubSub.DevboxInstanceEnded{source_pid: pid} = event
      assert pid == self()
    end
  end
end
