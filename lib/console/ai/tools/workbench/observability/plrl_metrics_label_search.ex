defmodule Console.AI.Tools.Workbench.Observability.Plrl.MetricsLabelSearch do
  use Console.AI.Tools.Workbench.Base
  alias Console.AI.Tools.Workbench.OutputSchema
  import Console.AI.Tools.Workbench.Observability.Plrl.Metrics, only: [build_tool_connection: 0]
  alias Console.AI.Tools.Workbench.Observability.MetricsLabelSearch
  alias Console.AI.Tools.Workbench.Observability.TimeRange

  embedded_schema do
    field :metric, :string
    field :query, :string
    field :label, :string
    field :limit, :integer

    embeds_one :time_range, TimeRange, on_replace: :update
  end

  @valid ~w(metric query label limit)a

  @json_schema Console.priv_file!("tools/workbench/observability/metric_label_search.json") |> Jason.decode!()

  def json_schema(), do: @json_schema
  def name(), do: "plrl_metric_label_search"
  def description(), do: "Search metric label names or label values in the Plural observability connection"

  def output_schema() do
    OutputSchema.object(
      results: OutputSchema.list([name: :string], "Omitted when nothing matches, so read it with .get")
    )
  end

  def changeset(model, attrs) do
    model
    |> cast(attrs, @valid)
    |> cast_embed(:time_range)
    |> validate_required([:metric])
  end

  def implement(%__MODULE__{metric: m, query: q, label: label, limit: l, time_range: time_range}) do
    with {:ok, conn} <- build_tool_connection() do
      tool = %MetricsLabelSearch{
        tool: conn,
        metric: m,
        query: q,
        label: label,
        limit: l,
        time_range: time_range
      }

      MetricsLabelSearch.implement(tool)
    end
  end

  def structured(%__MODULE__{metric: m, query: q, label: label, limit: l, time_range: time_range}) do
    with {:ok, conn} <- build_tool_connection() do
      %MetricsLabelSearch{
        tool: conn,
        metric: m,
        query: q,
        label: label,
        limit: l,
        time_range: time_range
      }
      |> MetricsLabelSearch.structured()
    end
  end
end
