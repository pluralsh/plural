defmodule Console.Deployments.Helm.Supervisor do
  use DynamicSupervisor
  alias Console.Deployments.Helm.Agent

  def start_link(init_arg \\ :ok) do
    DynamicSupervisor.start_link(__MODULE__, init_arg, name: __MODULE__)
  end

  def start_child(url) do
    child = %{
      id: url,
      start: {Agent, :start_link, [url]},
      restart: :temporary
    }
    DynamicSupervisor.start_child(__MODULE__, child)
  end

  @doc """
  The agent's pid, starting it if needed.  Every digest and tarball request comes through here, so a running agent is looked
  up in the registry's ets table instead of with a call to this supervisor, which would queue all of them in one process.
  """
  def ensure_child(url) do
    case Registry.lookup(Agent.registry(), {:helm, url}) do
      [{pid, _}] -> {:ok, pid}
      _ -> start_child(url)
    end
  end

  @impl true
  def init(_init_arg) do
    :ets.new(:helm_cache, [:set, :public, :named_table, write_concurrency: true, read_concurrency: true])
    DynamicSupervisor.init(strategy: :one_for_one, restart: :temporary)
  end

  def register(pid, tid) do
    :ets.insert(:helm_cache, {{:table, pid}, tid})
  end

  def deregister(pid) do
    :ets.delete(:helm_cache, {:table, pid})
  end

  def table(pid) do
    case :ets.lookup(:helm_cache, {:table, pid}) do
      [{{:table, ^pid}, tid}] -> {:ok, tid}
      _ -> {:error, :not_found}
    end
  end
end
