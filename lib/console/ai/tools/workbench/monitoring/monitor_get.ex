defmodule Console.AI.Tools.Workbench.Monitoring.MonitorGet do
  use Console.AI.Tools.Workbench.Base
  alias Console.AI.Tools.Workbench.OutputSchema
  import Console.AI.Tools.Agent.Base, only: [check_uuid: 2]
  alias Console.AI.Tools.Workbench.Monitoring

  embedded_schema do
    field :job, :map, virtual: true
    field :monitor_id, :binary_id
  end

  @json_schema Console.priv_file!("tools/workbench/monitoring/monitor_id.json") |> Jason.decode!()

  def name(_), do: "workbench_monitor"
  def json_schema(_), do: @json_schema

  def description(_),
    do: "Show a monitor from this workbench, including its typed query, threshold, schedule, state, investigation prompt, and modes."

  def output_schema(_) do
    OutputSchema.object(
      id: :string,
      name: :string,
      description: :string,
      alert_template: :string,
      severity: :string,
      state: :string,
      type: :string,
      evaluation_cron: :string,
      next_run_at: :string,
      last_run_at: :string,
      prompt: :string,
      modes: OutputSchema.open("Modes of the jobs it starts"),
      query: OutputSchema.open("Query"),
      threshold: OutputSchema.open("Threshold"),
      workbench_id: :string,
      service_id: :string,
      user_id: :string,
      inserted_at: :string,
      updated_at: :string
    )
  end

  def changeset(model, attrs) do
    model
    |> cast(attrs, [:monitor_id])
    |> check_uuid(:monitor_id)
    |> validate_required([:monitor_id])
  end

  def implement(%__MODULE__{job: job, monitor_id: id}), do: Monitoring.get_monitor(job, id)
end
