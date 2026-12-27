defmodule Console.Prom.Plugin do
  use PromEx.Plugin
  alias Console.Deployments.Statistics

  def metric_scope(:git_agent), do: ~w(console git agent)a
  def metric_scope(:cluster_count), do: ~w(console cluster count)a
  def metric_scope(:unhealthy_cluster_count), do: ~w(console unhealthy cluster count)a
  def metric_scope(:service_count), do: ~w(console service count)a
  def metric_scope(:failed_service_count), do: ~w(console failed service count)a
  def metric_scope(:stack_count), do: ~w(console stack count)a
  def metric_scope(:failed_stack_count), do: ~w(console failed stack count)a
  def metric_scope(:file_count), do: ~w(console file count)a
  def metric_scope(:file_size), do: ~w(console file size)a
  def metric_scope(:erlang_nodes), do: ~w(console erlang nodes count)a
  def metric_scope(:persisted_query_hit), do: ~w(console persisted query hit)a
  def metric_scope(:persisted_query_miss), do: ~w(console persisted query miss)a
  def metric_scope(:sentinel_run), do: ~w(console sentinel run)a
  def metric_scope(:sentinel_run_job), do: ~w(console sentinel run job)a
  def metric_scope(:ai_tokens), do: ~w(console ai tokens)a
  def metric_scope(:pubsub_queue), do: ~w(console pubsub queue)a

  def plural_metric(name), do: [:plrl | name]

  @impl true
  def event_metrics(_opts) do
    Event.build(
      :console_prom_event_metrics,
      [
        sum(
          plural_metric(~w(git agent count)a),
          event_name: metric_scope(:git_agent),
          measurement: :count,
          description: "The number of running git agents.",
          tags: [:url]
        ),
        sum(
          plural_metric(~w(persisted query hit)a),
          event_name: metric_scope(:persisted_query_hit),
          measurement: :count,
          description: "The number of persisted query hits."
        ),
        sum(
          plural_metric(~w(persisted query miss)a),
          event_name: metric_scope(:persisted_query_miss),
          measurement: :count,
          description: "The number of persisted query misses."
        ),
        sum(
          plural_metric(~w(sentinel run status count)a),
          event_name: metric_scope(:sentinel_run),
          measurement: :count,
          description: "The number of sentinel runs that have transitioned into each status, per sentinel.",
          tags: [:status, :sentinel]
        ),
        sum(
          plural_metric(~w(sentinel run job status count)a),
          event_name: metric_scope(:sentinel_run_job),
          measurement: :count,
          description: "The number of sentinel run jobs that have transitioned into each status, per cluster and sentinel.",
          tags: [:status, :cluster, :sentinel]
        ),
        sum(
          plural_metric(~w(ai tokens total)a),
          event_name: metric_scope(:ai_tokens),
          measurement: :count,
          description: "LLM tokens processed through Plural; rate() over it gives token throughput.",
          tags: [:source, :agent, :model, :type]
        )
      ]
    )
  end

  @impl true
  def polling_metrics(opts) do
    poll_rate = Keyword.get(opts, :poll_rate, :timer.seconds(30))

    [
      db_poller(poll_rate),
      fs_poller(poll_rate),
      dist_poller(:timer.seconds(10)),
      pubsub_poller(poll_rate)
    ]
  end

  defp db_poller(poll_rate) do
    Polling.build(
      :console_poll_db,
      poll_rate,
      {Statistics, :compile, []},
      [
        last_value(
          plural_metric(~w(cluster count)a),
          event_name: metric_scope(:cluster_count),
          description: "The total number of clusters managed by this instance.",
          measurement: :total
        ),
        last_value(
          plural_metric(~w(unhealthy cluster count)a),
          event_name: metric_scope(:unhealthy_cluster_count),
          description: "The total number of clusters managed by this instance.",
          measurement: :total
        ),
        last_value(
          plural_metric(~w(service count)a),
          event_name: metric_scope(:service_count),
          description: "The total number of services managed by this instance.",
          measurement: :total
        ),
        last_value(
          plural_metric(~w(failed service count)a),
          event_name: metric_scope(:failed_service_count),
          description: "The total number of services managed by this instance.",
          measurement: :total
        ),
        last_value(
          plural_metric(~w(stack count)a),
          event_name: metric_scope(:stack_count),
          description: "The total number of stacks managed by this instance.",
          measurement: :total
        ),
        last_value(
          plural_metric(~w(failed stack count)a),
          event_name: metric_scope(:failed_stack_count),
          description: "The total number of stacks managed by this instance.",
          measurement: :total
        ),
      ]
    )
  end

  defp fs_poller(poll_rate) do
    Polling.build(
      :console_poll_fs,
      poll_rate,
      {Statistics, :compile, []},
      [
        # Capture the total number of files and disk utilization from console file caches
        last_value(
          plural_metric(~w(local cache file count)a),
          event_name: metric_scope(:file_count),
          description: "The total number of files w/in local caches.",
          measurement: :total
        ),
        last_value(
          plural_metric(~w(local cache filesize)a),
          event_name: metric_scope(:file_size),
          description: "The total disk utilization from console file caches.",
          measurement: :total
        ),
      ]
    )
  end

  defp dist_poller(poll_rate) do
    Polling.build(
      :console_poll_fs,
      poll_rate,
      {Statistics, :compile_erlang, []},
      [
        # Capture the total number of files and disk utilization from console file caches
        last_value(
          plural_metric(~w(erlang nodes count)a),
          event_name: metric_scope(:erlang_nodes),
          description: "The total number of erlang nodes.",
          measurement: :total
        ),
      ]
    )
  end

  defp pubsub_poller(poll_rate) do
    Polling.build(
      :console_poll_pubsub,
      poll_rate,
      {Statistics, :compile_pubsub, []},
      [
        last_value(
          plural_metric(~w(pubsub queue length)a),
          event_name: metric_scope(:pubsub_queue),
          description: "Events waiting for each pubsub consumer to ask for them.",
          measurement: :length,
          tags: [:consumer]
        ),
        last_value(
          plural_metric(~w(pubsub queue dropped total)a),
          event_name: metric_scope(:pubsub_queue),
          description: "Events each pubsub consumer's queue has dropped since the node started, for being full.",
          measurement: :dropped,
          tags: [:consumer]
        ),
      ]
    )
  end
end
