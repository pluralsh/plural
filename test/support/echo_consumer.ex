defmodule Console.EchoConsumer do
  use Console.PubSub.Consumer, max_demand: 20

  def select?(_), do: true

  def handle_event(%{source_pid: pid} = event) do
    send(pid, {:event, event})
  end
end
