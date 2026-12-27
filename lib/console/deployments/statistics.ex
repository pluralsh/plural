defmodule Console.Deployments.Statistics do
  import Console.Prom.Plugin, only: [metric_scope: 1]
  use Nebulex.Caching
  alias Console.Repo
  alias Console.Schema.{Cluster, Service, Stack}

  @cache_adapter Console.conf(:cache_adapter)

  @decorate cacheable(cache: @cache_adapter, key: :cluster_count, opts: [ttl: :timer.minutes(30)])
  def clusters(), do: Repo.aggregate(Cluster.physical(), :count, :id)

  def info() do
    meter = Console.Prom.Meter.collect()

    %{
      clusters: Repo.aggregate(Cluster.physical(), :count, :id),
      services: Repo.aggregate(Service, :count, :id),
      bytes_ingested: meter[:bytes_ingested],
      tokens: meter[:tokens]
    }
  end

  def compile() do
    cluster_stats()
    service_stats()
    stack_stats()
  end

  def compile_erlang() do
    :telemetry.execute(metric_scope(:erlang_nodes), %{total: length(Node.list()) + 1}, %{})
  end

  @doc """
  Each pubsub consumer's backlog, and the events it's dropped for being too far behind, see `Console.PubSub.Queue`
  """
  def compile_pubsub() do
    for mod <- Console.PubSub.Consumer.consumers(),
        %{length: len, dropped: dropped} <- [Console.PubSub.Queue.stats(mod.__pubsub_queue__())] do
      :telemetry.execute(metric_scope(:pubsub_queue), %{length: len, dropped: dropped}, %{consumer: inspect(mod)})
    end
  end

  defp cluster_stats() do
    Cluster.stats()
    |> Console.Repo.one()
    |> case do
      %{unhealthy: h, count: c} ->
        :telemetry.execute(metric_scope(:cluster_count), %{total: c}, %{})
        :telemetry.execute(metric_scope(:unhealthy_cluster_count), %{total: h}, %{})
      _ -> :ok
    end
  end

  defp service_stats() do
    Service.stats()
    |> Console.Repo.one()
    |> case do
      %{unhealthy: h, count: c} ->
        :telemetry.execute(metric_scope(:service_count), %{total: c}, %{})
        :telemetry.execute(metric_scope(:failed_service_count), %{total: h}, %{})
      _ -> :ok
    end
  end

  defp stack_stats() do
    Stack.stats()
    |> Console.Repo.one()
    |> case do
      %{unhealthy: h, count: c} ->
        :telemetry.execute(metric_scope(:stack_count), %{total: c}, %{})
        :telemetry.execute(metric_scope(:failed_stack_count), %{total: h}, %{})
      _ -> :ok
    end
  end
end
