defmodule Console.AI.Tools.Workbench.Integration.ServiceNow.ListStates do
  @moduledoc false

  use Console.AI.Tools.Workbench.Base
  alias Console.AI.Tools.Workbench.OutputSchema

  alias Console.AI.Tools.Workbench.Integration.ServiceNow.Client
  alias Console.Schema.WorkbenchTool

  embedded_schema do
    field :tool,      :map, virtual: true
    field :table,     :string
    field :record_id, :string
    field :field,     :string
  end

  @json_schema Console.priv_file!("tools/workbench/integration/service_now/list_states.json") |> Jason.decode!()

  def name(%__MODULE__{tool: %WorkbenchTool{name: name}}), do: "service_now_#{name}_list_states"

  def description(%__MODULE__{tool: %WorkbenchTool{name: name}}),
    do:
      "List the states a ServiceNow ticket can be in using the #{name} connection. For a change request with record_id it returns the states the change can move to next, with their conditions. Pass field to list the choices of another choice field instead, for example close_code to find the valid resolution codes before resolving an incident. Use it before transition_record. Requests track their progress in request_state and requested items in stage, while their state often stays open until they close, so pass field request_state or stage to list those values."

  def json_schema(%__MODULE__{}), do: @json_schema

  def output_schema(_) do
    OutputSchema.open(
      "What was listed depends on the arguments",
      table: :string,
      sysId: :string,
      field: :string,
      states: {:any, "The states of the table"},
      nextStates: {:any, "The states a change request can move to"},
      choices: {:any, "The choices of the field"}
    )
  end

  def changeset(model, attrs) do
    model
    |> cast(attrs, [:table, :record_id, :field])
    |> validate_required([:table])
    |> validate_inclusion(:table, Client.tables())
  end

  def implement(%__MODULE__{table: "change_request", record_id: id, field: field} = model)
      when nonempty_string(id) and field in [nil, "state"] do
    with {:ok, client} <- Client.build(model.tool),
         {:ok, sys_id} <- Client.resolve_sys_id(client, model.table, id),
         {:ok, next} <- Client.change_get(client, "/change/#{Client.segment(sys_id)}/nextstates") do
      Jason.encode(%{"table" => model.table, "sysId" => sys_id, "nextStates" => next["result"] || next})
    end
  end

  def implement(%__MODULE__{field: field} = model) when nonempty_string(field) and field != "state" do
    with {:ok, client} <- Client.build(model.tool),
         {:ok, choices} <- Client.field_choices(client, model.table, field) do
      Jason.encode(%{"table" => model.table, "field" => field, "choices" => choices})
    end
  end

  def implement(%__MODULE__{} = model) do
    with {:ok, client} <- Client.build(model.tool),
         {:ok, choices} <- Client.state_choices(client, model.table) do
      Jason.encode(%{"table" => model.table, "states" => choices})
    end
  end
end
