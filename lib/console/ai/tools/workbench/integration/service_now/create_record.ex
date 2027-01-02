defmodule Console.AI.Tools.Workbench.Integration.ServiceNow.CreateRecord do
  @moduledoc false

  use Console.AI.Tools.Workbench.Base
  alias Console.AI.Tools.Workbench.OutputSchema

  alias Console.AI.Tools.Workbench.Integration.ServiceNow.Client
  alias Console.Schema.WorkbenchTool

  embedded_schema do
    field :tool,              :map, virtual: true
    field :table,             :string
    field :short_description, :string
    field :description,       :string
    field :fields,            :map, default: %{}
  end

  @json_schema Console.priv_file!("tools/workbench/integration/service_now/create_record.json") |> Jason.decode!()

  def name(%__MODULE__{tool: %WorkbenchTool{name: name}}), do: "service_now_#{name}_create_record"

  def description(%__MODULE__{tool: %WorkbenchTool{name: name}}),
    do:
      "Create a ServiceNow ticket (incident, change request, problem or catalog task) using the #{name} connection. Requests (REQ) and requested items (RITM) come from ordering a catalog item and cannot be created here."

  def json_schema(%__MODULE__{}), do: @json_schema

  def output_schema(_) do
    OutputSchema.open("ServiceNow response", result: OutputSchema.map(:any, "ServiceNow record, by column name"))
  end

  def changeset(model, attrs) do
    model
    |> cast(attrs, [:table, :short_description, :description, :fields])
    |> validate_required([:table, :short_description])
    |> validate_inclusion(:table, Client.creatable_tables(),
      message: "must be one of #{Enum.join(Client.creatable_tables(), ", ")}, requests and requested items are created by ordering a catalog item"
    )
  end

  def implement(%__MODULE__{} = model) do
    with {:ok, client} <- Client.build(model.tool),
         {:ok, path} <- Client.table_path(model.table),
         {:ok, record} <-
           Client.post(client, path, body(model), %{sysparm_exclude_reference_link: true}) do
      Jason.encode(record)
    end
  end

  defp body(model) do
    model.fields
    |> Map.new()
    |> Map.put("short_description", model.short_description)
    |> maybe_put("description", model.description)
  end

  defp maybe_put(body, key, value) when nonempty_string(value), do: Map.put(body, key, value)
  defp maybe_put(body, _, _), do: body
end
