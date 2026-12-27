defmodule Console.PubSub.Consumer do
  @moduledoc """
  A consumer of `Console.PubSub.Broadcaster` events.  Each runs under its own supervisor next to its own bounded
  `Console.PubSub.Queue`, which the broadcaster fills with the events its `select?/1` takes, and which it drains as
  fast as it handles them (`max_demand` at once, each in its own task).  So a slow consumer only ever backs up, and
  past its queue's bound drops, its own events.
  """
  alias Console.PubSub.Queue

  defmacro __using__(opts) do
    demand = Keyword.fetch!(opts, :max_demand)
    proto = Keyword.get(opts, :protocol)
    quote do
      use ConsumerSupervisor
      import Console.PubSub.Consumer
      @proto unquote(proto)
      @any_proto Module.concat(unquote(proto), Any)

      def child_spec(arg) do
        %{id: __MODULE__, type: :supervisor, start: {Console.PubSub.Consumer, :start_link, [__MODULE__, arg]}}
      end

      @doc false
      def __pubsub_queue__(), do: Module.concat(__MODULE__, Queue)

      def init(_arg) do
        children = [%{id: Console.Consumers.Worker, start: {Console.Consumers.Worker, :start_link, [__MODULE__]}, restart: :temporary}]
        opts = [strategy: :one_for_one, subscribe_to: [{__pubsub_queue__(), max_demand: unquote(demand)}]]
        ConsumerSupervisor.init(children, opts)
      end

      # runs in the process notifying of every event, so overrides must stay cheap pattern matches
      def select?(event), do: implemented(@proto, @any_proto, event)

      defoverridable select?: 1, child_spec: 1
    end
  end

  @doc false
  # the queue first, so a restarted consumer resubscribes to a queue still holding what it hadn't asked for yet
  def start_link(mod, arg) do
    Supervisor.start_link([
      {Queue, name: mod.__pubsub_queue__()},
      %{id: mod, start: {ConsumerSupervisor, :start_link, [mod, arg]}, type: :supervisor}
    ], strategy: :rest_for_one)
  end

  @doc "The configured consumers of `Console.PubSub.Broadcaster` events"
  @spec consumers() :: [module]
  def consumers() do
    Enum.filter(Application.get_env(:console, :consumers) || [], &(Code.ensure_loaded?(&1) and function_exported?(&1, :__pubsub_queue__, 0)))
  end

  def implemented(protocol, any_mod, arg) when is_atom(protocol) and is_atom(any_mod) do
    case protocol.impl_for(arg) do
      nil      -> false
      ^any_mod -> false
      _        -> true
    end
  end
  def implemented(_protocol, _any_mod, _arg), do: false
end

defmodule Console.Consumers.Worker do
  def start_link(handler, event) do
    Task.start_link(fn ->
      handler.handle_event(event)
    end)
  end
end
