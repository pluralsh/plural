defmodule Console.AI.Tools.Workbench.Observability.Plrl.LogsAggregate do
  use Console.AI.Tools.Workbench.Base
  alias Console.AI.Tools.Workbench.OutputSchema
  import Piazza.Ecto.Schema
  alias Console.AI.Tools.Workbench.Observability.TimeRange
  alias Console.AI.Tools.Workbench.Observability.Plrl.Logs
  alias Console.AI.Tools.Workbench.Output
  alias Console.Logs.{Query, Provider}

  embedded_schema do
    field :user,       :map, virtual: true
    field :service_id, :string
    field :cluster_id, :string
    field :query,      :string
    field :limit,      :integer
    field :bucket_size, :string
    field :operator,   Console.Schema.Monitor.Operator, default: :or

    embeds_many :facets, Facet, on_replace: :delete, primary_key: false do
      field :name,  :string
      field :value, :string
    end

    embeds_one :time_range, TimeRange, on_replace: :update
  end

  @valid ~w(service_id cluster_id query limit bucket_size operator)a

  def json_schema(_),
    do:
      Console.priv_file!("tools/workbench/observability/plrl_logs_aggregate.json")
      |> Jason.decode!()
  def name(_), do: "plrl_logs_aggregate"
  def description(_), do: "Gather log count metrics from Plural's built-in log aggregation integration, especially useful for detecting spikes in logs during certain time periods.  This requires either a Plural service_id or Plural cluster_id to be provided to authorize log extraction"

  def output_schema(_), do: OutputSchema.list(timestamp: :string, count: :integer, level: :string)

  def changeset(model, attrs) do
    model
    |> cast(attrs, @valid)
    |> cast_embed(:time_range)
    |> TimeRange.put_default()
    |> cast_embed(:facets, with: &facet_changeset/2)
    |> validate_one_present([:service_id, :cluster_id])
    |> validate_required([:query, :bucket_size])
  end

  defp facet_changeset(model, attrs) do
    model
    |> cast(attrs, [:name, :value])
    |> validate_required([:name, :value])
  end

  def implement(%__MODULE__{user: user} = logs) do
    query = Logs.logs_query(logs)
    with {:ok, query} <- Query.accessible(query, user),
         {:ok, logs} <- Provider.aggregate(query),
         {:ok, content} <- Jason.encode(logs) do
      {:ok, Output.truncate(content)}
    end
  end

  def structured(%__MODULE__{user: user} = logs) do
    query = Logs.logs_query(logs)

    with {:ok, query} <- Query.accessible(query, user),
         {:ok, buckets} <- Provider.aggregate(query) do
      {:ok, buckets}
    end
  end
end
