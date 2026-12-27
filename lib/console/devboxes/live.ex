defmodule Console.Devboxes.Live do
  @moduledoc """
  Publishes devbox events to GraphQL subscribers directly from the caller, then hands them to the broadcaster for
  every other consumer.

  The `Rtc` consumer handles each event in its own task, off its own queue, so events for one instance could go out
  in any order and behind whatever else it's publishing. Devbox clients wait on these events (a question the agent
  is blocked on, a thread's state), so they don't queue behind that. `Console.PubSub.Consumers.Rtc` doesn't select
  them (`direct?/1`), so each goes out once, in the order the caller publishes it.
  """
  import Console.Services.Base, only: [handle_notify: 3]
  require Logger
  alias Console.PubSub

  @direct [
    PubSub.DevboxInstanceCreated,
    PubSub.DevboxInstanceUpdated,
    PubSub.DevboxInstanceEnded,
    PubSub.DevboxThreadUpdated,
    PubSub.DevboxInstanceIndexUpdated,
    PubSub.DevboxSnapshotUpdated,
    PubSub.DevboxPullRequestJobUpdated
  ]

  @doc "Whether an event is published to subscribers by `notify/3` rather than by the `Rtc` consumer."
  @spec direct?(struct) :: boolean
  def direct?(%mod{}), do: mod in @direct
  def direct?(_), do: false

  @doc """
  Publishes `resource` as an `event_type` event to subscribers now, and to the broadcaster's other consumers. Returns
  what `Console.Services.Base.handle_notify/3` does.
  """
  @spec notify(module, term, map | keyword) :: {:ok, term} | {:error, term}
  def notify(event_type, resource, additional \\ %{}) when event_type in @direct do
    publish(struct(event_type, item: resource))
    handle_notify(event_type, resource, additional)
  end

  # a failed publish costs subscribers this update (they recover with a refetch), never the caller's write
  defp publish(event) do
    Console.PubSub.Consumers.Rtc.handle_event(event)
  rescue
    e -> Logger.error("failed to publish #{inspect(event.__struct__)}: #{Exception.message(e)}")
  end
end
