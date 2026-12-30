defmodule Console.GraphQl.Observability do
  use Console.GraphQl.Schema.Base
  alias Console.GraphQl.Resolvers.Observability
  alias Console.Middleware.ObservabilityClient

  enum :autoscaling_target do
    value :statefulset
    value :deployment
  end

  input_object :label_input do
    field :name,  :string
    field :value, :string
  end

  input_object :log_time_range do
    field :before,   :datetime
    field :after,    :datetime
    field :duration, :string
    field :reverse,  :boolean
  end

  input_object :log_facet_input do
    field :key,   non_null(:string)
    field :value, non_null(:string)
  end

  # bucket_size is the size of the bucket to aggregate by (ex: 1m, 5m, 1h, 1d as time intervals)
  input_object :log_aggregation_input do
    field :bucket_size,    :string
    field :group_by_level, :boolean, description: "count each bucket per log level, setting level on every bucket"
  end

  @desc "A log level, as loki's detected_level normalizes it"
  enum :log_level do
    value :trace
    value :debug
    value :info
    value :warn
    value :error
    value :critical
    value :fatal
    value :unknown
  end

  enum :log_query_operator do
    value :and
    value :or
  end

  object :dashboard do
    field :id,   non_null(:string), resolve: fn %{metadata: %{name: n}}, _, _ -> {:ok, n} end
    field :spec, non_null(:dashboard_spec)
  end

  object :dashboard_spec do
    field :name,        :string
    field :description, :string
    field :timeslices,  list_of(:string)
    field :labels,      list_of(:dashboard_label)
    field :graphs,      list_of(:dashboard_graph)
  end

  object :dashboard_label do
    field :name,   non_null(:string)
    field :values, list_of(:string)
  end

  object :dashboard_graph do
    field :name,    non_null(:string)
    field :queries, list_of(:dashboard_metric)
    field :format,  :string
  end

  object :dashboard_metric do
    field :legend, :string
    field :query,  :string
    field :results, list_of(:metric_result)
  end

  object :metric_response do
    field :name,   :string, description: "the metric name, for backends that report it separately from the labels in `metric`"
    field :metric, :map, resolve: fn
      %{labels: labels}, _, _ -> {:ok, labels}
      result, _, _ -> {:ok, Map.get(result, :metric)}
    end
    field :values, list_of(:metric_result), resolve: fn
      %{samples: samples}, _, _ when is_list(samples) ->
        {:ok, Enum.map(samples, &%{timestamp: DateTime.to_unix(&1.timestamp, :millisecond) / 1000, value: &1.value})}
      %{values: [ts, val]}, _, _ when is_float(ts) or is_integer(ts) ->
        {:ok, [%{timestamp: ts, value: val}]}
      %{values: vals}, _, _ when is_list(vals) ->
        {:ok, Enum.map(vals, fn [ts, val] -> %{timestamp: ts, value: val} end)}
      _, _, _ -> {:ok, []}
    end
  end

  object :metric_point_response do
    field :metric, :map
    field :value, :metric_result, resolve: fn
      %{value: [ts, val]}, _, _ when is_float(ts) or is_integer(ts) ->
        {:ok, %{timestamp: ts, value: val}}
      _, _, _ -> {:ok, nil}
    end
  end

  object :log_line do
    field :timestamp, :datetime
    field :log,       :string
    field :facets,    list_of(:log_facet)
  end

  object :log_facet do
    field :key,   non_null(:string)
    field :value, :string
  end

  object :log_facet_detail do
    field :label, non_null(:string)
    field :count, non_null(:integer)
  end

  object :observability_queries do
    field :dashboards, list_of(:dashboard) do
      middleware Authenticated
      arg :repo, non_null(:string)
      middleware Rbac, perm: :read, arg: :repo

      safe_resolve &Observability.resolve_dashboards/2
    end

    field :dashboard, :dashboard do
      middleware Authenticated
      arg :repo,   non_null(:string)
      arg :name,   non_null(:string)
      arg :step,   :string
      arg :offset, :integer
      arg :labels, list_of(:label_input)
      middleware Rbac, perm: :read, arg: :repo

      safe_resolve &Observability.resolve_dashboard/2
    end

    field :metric, list_of(:metric_response), deprecate: "raw queries are no longer supported, use the metrics and logs of a cluster or service" do
      middleware Console.Middleware.Deprecated, "raw queries are no longer supported, use the metrics and logs of a cluster or service"
      middleware Authenticated

      arg :query,      non_null(:string)
      arg :offset,     :integer
      arg :step,       :string
      arg :cluster_id, :id

      middleware ObservabilityClient, :prometheus
      safe_resolve &Observability.resolve_metric/2
    end

    field :log_aggregation, list_of(:log_line) do
      middleware Authenticated
      arg :service_id, :id
      arg :cluster_id, :id
      arg :query,      :string
      arg :time,       :log_time_range
      arg :limit,      :integer
      arg :operator,   :log_query_operator
      arg :facets,     list_of(:log_facet_input)
      arg :node,       :string, description: "only logs from pods on this node"
      arg :levels,     list_of(:log_level), description: "only logs at one of these levels"

      resolve &Observability.list_logs/2
    end

    field :log_labels, list_of(:log_facet_detail) do
      middleware Authenticated
      arg :service_id, :id
      arg :cluster_id, :id
      arg :query,      :string
      arg :time,       :log_time_range
      arg :field,      non_null(:string)
      arg :node,       :string, description: "only logs from pods on this node"
      arg :levels,     list_of(:log_level), description: "only logs at one of these levels"

      resolve &Observability.list_log_labels/2
    end

    field :log_aggregation_buckets, list_of(:log_aggregation_bucket) do
      middleware Authenticated
      arg :service_id,  :id
      arg :cluster_id,  :id
      arg :query,       :string
      arg :time,        :log_time_range
      arg :aggregation, :log_aggregation_input
      arg :operator,    :log_query_operator
      arg :facets,      list_of(:log_facet_input)
      arg :node,        :string, description: "only logs from pods on this node"
      arg :levels,      list_of(:log_level), description: "only logs at one of these levels"

      resolve &Observability.list_log_aggregations/2
    end

    field :logs, list_of(:log_stream), deprecate: "raw queries are no longer supported, use the metrics and logs of a cluster or service" do
      middleware Console.Middleware.Deprecated, "raw queries are no longer supported, use the metrics and logs of a cluster or service"
      middleware Authenticated

      arg :query,      non_null(:string)
      arg :start,      :long
      arg :end,        :long
      arg :limit,      non_null(:integer)
      arg :cluster_id, :id

      middleware ObservabilityClient, :loki
      safe_resolve &Observability.resolve_logs/2
    end

    field :scaling_recommendation, :vertical_pod_autoscaler do
      middleware Authenticated
      arg :kind,      non_null(:autoscaling_target)
      arg :namespace, non_null(:string)
      arg :name,      non_null(:string)

      safe_resolve &Observability.resolve_scaling_recommendation/2
    end
  end

  object :log_aggregation_bucket do
    field :timestamp, :datetime
    field :count, :integer
    field :level, :log_level, description: "the level counted, when grouping by level"
  end
end
