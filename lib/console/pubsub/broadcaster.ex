defmodule Console.PubSub.Broadcaster do
  @moduledoc """
  Hands events to the consumers that want them.

  Each consumer selects its events (`select?/1`) here, in the notifying process, and gets them on its own bounded
  `Console.PubSub.Queue`.  This replaced a single GenStage producer with a `BroadcastDispatcher`, which kept every
  event in one unbounded queue until its slowest consumer asked for more: one slow consumer held back every
  event for all the others, and an event no consumer wanted (every live devbox delta) was still held there, so
  that one process grew without bound on a node with a busy event source.
  """
  require Logger
  alias Console.PubSub.{Consumer, Queue}

  @doc "Sends an event, asynchronously, to every consumer that selects it"
  @spec notify(struct) :: :ok
  def notify(event) do
    event = %{event | source_pid: event.source_pid || self()}
    for mod <- Consumer.consumers(), selects?(mod, event),
      do: Queue.push(mod.__pubsub_queue__(), event)
    :ok
  end

  # a bad selector costs its consumer the event, never the notifier's write
  defp selects?(mod, event) do
    mod.select?(event)
  rescue
    e ->
      Logger.error("pubsub consumer #{inspect(mod)} failed to select #{inspect(event.__struct__)}: #{Exception.message(e)}")
      false
  end
end
