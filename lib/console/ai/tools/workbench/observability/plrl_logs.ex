defmodule Console.AI.Tools.Workbench.Observability.Plrl.Logs do
  use Console.AI.Tools.Workbench.Base
  alias Console.AI.Tools.Workbench.OutputSchema
  import Piazza.Ecto.Schema
  alias Console.AI.Tools.Workbench.Observability.{TimeRange, LogOutput}
  alias Console.Logs.{Query, Provider, Time, Line}
  alias Console.AI.Tools.Workbench.Output

  embedded_schema do
    field :user,       :map, virtual: true
    field :service_id, :string
    field :cluster_id, :string
    field :query,      :string
    field :limit,      :integer
    field :operator,   Console.Schema.Monitor.Operator, default: :or

    embeds_many :facets, Facet, on_replace: :delete, primary_key: false do
      field :name,  :string
      field :value, :string
    end

    embeds_one :time_range, TimeRange, on_replace: :update
  end

  @valid ~w(service_id cluster_id query limit operator)a

  @json_schema Console.priv_file!("tools/workbench/observability/plrl_logs.json") |> Jason.decode!()

  def json_schema(_), do: @json_schema
  def name(_), do: "plrl_logs"
  def description(_), do: "Gather logs from the Plural's built-in log aggregation integration.  This requires either a Plural service_id or Plural cluster_id to be provided to authorize log extraction"

  def output_schema(_) do
    OutputSchema.object(
      entry_format: :string,
      common_labels: OutputSchema.map(:string, "Labels every line shares, omitted if there are none"),
      streams: OutputSchema.list(
        labels: OutputSchema.map(:string, "Omitted if empty"),
        entries: OutputSchema.list(OutputSchema.list(:any), "[unix_millis, message] pairs")
      )
    )
  end

  def changeset(model, attrs) do
    model
    |> cast(attrs, @valid)
    |> cast_embed(:time_range)
    |> TimeRange.put_default()
    |> cast_embed(:facets, with: &facet_changeset/2)
    |> validate_one_present([:service_id, :cluster_id])
  end

  defp facet_changeset(model, attrs) do
    model
    |> cast(attrs, [:name, :value])
    |> validate_required([:name, :value])
  end

  @log_limit 500

  def implement(%__MODULE__{user: user} = logs) do
    query = logs_query(logs)
    with {:ok, query} <- Query.accessible(query, user),
         {:ok, logs} <- Provider.query(query),
         logs = Enum.map(logs, &to_log/1),
         {:ok, content} <- Output.json(LogOutput.model_output(logs)) do
      {:ok, %{content: content, logs: Enum.take(logs, @log_limit)}}
    end
  end

  def structured(%__MODULE__{} = logs) do
    query = logs_query(logs)

    with {:ok, logs} <- Provider.query(query) do
      {:ok, Enum.map(logs, &to_log/1)}
    end
  end

  defp to_log(%Line{} = line) do
    %{
      timestamp: line.timestamp,
      message: line.log,
      labels: Map.new(line.facets, &{&1.key, &1.value}),
    }
  end

  def logs_query(%{query: q, limit: l, facets: f, time_range: tr, operator: op} = logs) do
    Query.new(
      service_id: Map.get(logs, :service_id),
      cluster_id: Map.get(logs, :cluster_id),
      query: q,
      limit: l,
      operator: op,
      facets: Enum.map(f || [], & %{key: &1.name, value: &1.value}),
      bucket_size: Map.get(logs, :bucket_size),
      time: to_time(tr)
    )
  end

  defp to_time(%{start: %{} = start_ts, end: %{} = end_ts}) do
    %Time{before: end_ts, after: start_ts}
  end

  defp to_time(_) do
    %{start: start_ts, end: end_ts} = TimeRange.default()
    %Time{before: end_ts, after: start_ts}
  end
end
