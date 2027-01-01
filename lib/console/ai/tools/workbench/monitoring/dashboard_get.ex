defmodule Console.AI.Tools.Workbench.Monitoring.DashboardGet do
  use Console.AI.Tools.Workbench.Base
  alias Console.AI.Tools.Workbench.OutputSchema
  import Console.AI.Tools.Agent.Base, only: [check_uuid: 2]
  alias Console.AI.Tools.Workbench.Monitoring

  embedded_schema do
    field :job, :map, virtual: true
    field :dashboard_id, :binary_id
  end

  @json_schema Console.priv_file!("tools/workbench/monitoring/dashboard_id.json") |> Jason.decode!()

  def name(_), do: "workbench_dashboard"
  def json_schema(_), do: @json_schema

  def description(_),
    do: "Show a dashboard from this workbench, including its graph layouts, variable inputs, and observability data sources."

  def output_schema(_) do
    OutputSchema.object(
      id: :string,
      name: :string,
      description: :string,
      workbench_id: :string,
      graphs: OutputSchema.list(OutputSchema.open("Graph", identifier: :string, type: :string)),
      inputs: OutputSchema.list(OutputSchema.open("Variable input", name: :string)),
      inserted_at: :string,
      updated_at: :string
    )
  end

  def changeset(model, attrs) do
    model
    |> cast(attrs, [:dashboard_id])
    |> check_uuid(:dashboard_id)
    |> validate_required([:dashboard_id])
  end

  def implement(%__MODULE__{job: job, dashboard_id: id}), do: Monitoring.get_dashboard(job, id)
end
