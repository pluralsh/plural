defmodule Console.AI.Tools.Workbench.Observability.Plrl.LogLabels do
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
    field :field,      :string
    field :limit,      :integer
    field :operator,   Console.Schema.Monitor.Operator, default: :or

    embeds_many :facets, Facet, on_replace: :delete, primary_key: false do
      field :name,  :string
      field :value, :string
    end

    embeds_one :time_range, TimeRange, on_replace: :update
  end

  @valid ~w(service_id cluster_id query limit field operator)a

  @json_schema Console.priv_file!("tools/workbench/observability/plrl_logs_labels.json") |> Jason.decode!()

  def json_schema(_), do: @json_schema
  def name(_), do: "plrl_logs_facets"
  def description(_), do: "Gather log facets from Plural's built-in log aggregation integration.  If you want to find the values for a specific facet, provide the `field` parameter.  This requires either a Plural service_id or Plural cluster_id to be provided to authorize log extraction"

  def output_schema(_), do: OutputSchema.list(OutputSchema.open("A label value", label: :string, count: :integer))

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

  def implement(%__MODULE__{user: user, field: field} = logs) do
    query = Logs.logs_query(logs) |> Map.put(:field, field)
    with {:ok, query} <- Query.accessible(query, user),
         {:ok, labels} <- Provider.labels(query),
         {:ok, content} <- Jason.encode(labels) do
      {:ok, Output.truncate(content)}
    end
  end

  def structured(%__MODULE__{user: user, field: field} = logs) do
    query = Logs.logs_query(logs) |> Map.put(:field, field)

    with {:ok, query} <- Query.accessible(query, user),
         {:ok, labels} <- Provider.labels(query) do
      {:ok, Enum.map(labels, & &1.label)}
    end
  end
end
