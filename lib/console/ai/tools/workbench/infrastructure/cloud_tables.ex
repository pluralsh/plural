defmodule Console.AI.Tools.Workbench.Infrastructure.CloudTables do
  use Console.AI.Tools.Agent.Base
  alias Console.AI.Tools.Workbench.OutputSchema
  alias Console.Schema.{CloudConnection, WorkbenchTool}
  alias Cloudquery.TablesInput

  embedded_schema do
    field :tool, :map, virtual: true
    field :table, :string
  end

  @valid ~w(table)a

  def output_schema(_) do
    OutputSchema.object(
      result: OutputSchema.list(:string, "Table names, omitted when nothing matches, so read it with .get")
    )
  end

  def changeset(model, attrs) do
    model
    |> cast(attrs, @valid)
  end

  @json_schema Console.priv_file!("tools/workbench/infrastructure/cloud_tables.json") |> Jason.decode!()

  def json_schema(_), do: @json_schema
  def name(%__MODULE__{tool: %{name: name}}), do: "cloud_tables_#{name}"
  def name(_), do: "cloud_tables"
  def description(%__MODULE__{tool: %WorkbenchTool{cloud_connection: %CloudConnection{provider: provider}}}),
    do: "Shows the available tables for querying a #{provider} cloud account using sql. Can also fuzzy search for certain tables using the table parameter to save tokens."
  def description(_),
    do: "Shows the available tables for querying a cloud account using sql. Can also fuzzy search for certain tables using the table parameter to save tokens."

  def implement(%__MODULE__{tool: %WorkbenchTool{cloud_connection: %CloudConnection{} = connection}, table: table}) do
    with %{} = pb <- to_pb(connection) || {:error, "cloud connection is missing provider credentials"},
         {:ok, client} <- Client.connect(),
         input = %TablesInput{connection: pb, table: table},
         {:ok, output} <- Stub.tables(client, input, Client.cloud_query_rpc_opts()) do
      Protobuf.JSON.encode(output)
    end
  end
  def implement(_), do: {:error, "cloud tables tool is missing a cloud connection"}
end
