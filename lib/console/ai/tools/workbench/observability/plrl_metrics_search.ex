defmodule Console.AI.Tools.Workbench.Observability.Plrl.MetricsSearch do
  use Console.AI.Tools.Workbench.Base
  alias Console.AI.Tools.Workbench.OutputSchema
  import Console.AI.Tools.Workbench.Observability.Plrl.Metrics, only: [build_tool_connection: 0]
  alias Console.AI.Tools.Workbench.Observability.MetricsSearch

  embedded_schema do
    field :query, :string
    field :limit, :integer
  end

  @valid ~w(query limit)a

  @json_schema Console.priv_file!("tools/workbench/observability/metric_search.json") |> Jason.decode!()

  def json_schema(), do: @json_schema
  def name(), do: "plrl_metrics_search"
  def description(), do: "Search for metric names in the (prometheus-compatible) Plural observability connection"

  def output_schema() do
    OutputSchema.object(
      metrics: OutputSchema.list([name: :string], "Omitted when nothing matches, so read it with .get")
    )
  end

  def changeset(model, attrs) do
    model
    |> cast(attrs, @valid)
    |> validate_required([:query])
  end

  def implement(%__MODULE__{query: q, limit: l}) do
    with {:ok, conn} <- build_tool_connection() do
      tool = %MetricsSearch{tool: conn, query: q, limit: l}
      MetricsSearch.implement(tool)
    end
  end
end
