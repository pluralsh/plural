defmodule Console.PubSub.Consumers.Siem do
  @moduledoc """
  Exports audit relevant events to the configured SIEM sinks.  `select?/1` runs at publish time, so events
  never reach a worker (and no collector starts) unless a sink is configured.
  """
  use Console.PubSub.Consumer,
    broadcaster: Console.PubSub.Broadcaster,
    max_demand: 100,
    protocol: Console.PubSub.Siemable
  alias Console.PubSub.Siemable
  alias Console.Siem.Event

  def select?(event), do: super(event) and Console.Siem.enabled?()

  def handle_event(event) do
    with %Event{} = siem <- Siemable.siem(event) do
      Console.Siem.submit(siem)
    end
  end
end
