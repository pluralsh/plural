defmodule Console.AI.Tools.Workbench.Observability.Logs do
  use Console.AI.Tools.Workbench.Base
  alias Console.AI.Tools.Workbench.OutputSchema
  alias Console.AI.Tools.Workbench.Observability.{TimeRange, Metrics, LogOutput}
  alias CloudQuery.Client
  alias Toolquery.ToolQuery.{Stub}
  alias Toolquery.{
    LogsQueryInput,
    LogsQueryOutput,
    LogsQueryFacet,
    LogsOptions,
    AzureLogsOptions,
    LogEntry
  }
  alias Console.AI.Workbench.Conversion
  alias Console.AI.Tools.Workbench.Output

  embedded_schema do
    field :tool,  :map, virtual: true
    field :query, :string
    field :limit, :integer

    embeds_one :options, Options, on_replace: :update, primary_key: false do
      embeds_one :azure, Azure, on_replace: :update, primary_key: false do
        field :resource_id, :string
      end
    end

    embeds_many :facets, Facet, on_replace: :delete, primary_key: false do
      field :name,  :string
      field :value, :string
    end

    embeds_one :time_range, TimeRange, on_replace: :update
  end

  @valid ~w(query limit)a
  @default_schema Console.priv_file!("tools/workbench/observability/logs.json") |> Jason.decode!()
  @azure_schema Console.priv_file!("tools/workbench/observability/logs_azure.json") |> Jason.decode!()

  def json_schema(%{tool: %{tool: :azure}}), do: @azure_schema
  def json_schema(_), do: @default_schema
  def name(%__MODULE__{tool: %{name: n}}), do: "workbench_observability_logs_#{n}"
  def description(%__MODULE__{tool: %{name: n} = t}),
    do: String.trim("Gather logs from the #{n} observability connection. Leave the query empty to page logs without a text filter. #{Metrics.provider_hint(t)}#{query_hint(t)}#{facet_hint(t)}")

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
    |> cast_embed(:options, with: &options_changeset/2)
    |> cast_embed(:time_range)
    |> TimeRange.put_default()
    |> cast_embed(:facets, with: &facet_changeset/2)
  end

  defp options_changeset(model, attrs) do
    model
    |> cast(attrs, [])
    |> cast_embed(:azure, with: &azure_options_changeset/2)
  end

  defp azure_options_changeset(model, attrs) do
    cast(model, attrs, [:resource_id])
  end

  defp facet_changeset(model, attrs) do
    model
    |> cast(attrs, [:name, :value])
    |> validate_required([:name, :value])
  end

  @log_limit 500

  def implement(%__MODULE__{} = tool) do
    with {:ok, conn} <- Client.connect(),
         {:ok, input} <- input(TimeRange.ensure(tool)),
         {:ok, %LogsQueryOutput{} = output} <- Stub.logs(conn, input, Client.logs_rpc_opts()),
         logs = Enum.map(output.logs, &to_log/1),
         {:ok, content} <- Output.json(LogOutput.model_output(logs)) do
      {:ok, %{content: content, logs: Enum.take(logs, @log_limit)}}
    end
  end

  def structured(%__MODULE__{} = tool) do
    with {:ok, conn} <- Client.connect(),
         {:ok, input} <- input(TimeRange.ensure(tool)),
         {:ok, %LogsQueryOutput{} = output} <- Stub.logs(conn, input, Client.logs_rpc_opts()) do
      {:ok, Enum.map(output.logs, &to_log/1)}
    end
  end

  defp to_log(%LogEntry{} = log) do
    %{
      timestamp: TimeRange.to_datetime(log.timestamp),
      message: log.message,
      labels: log.labels,
    }
  end

  defp input(%__MODULE__{tool: tool, query: q, limit: l, time_range: tr, facets: fs, options: options}) do
    with {:ok, connection} <- Conversion.to_proto(tool) do
      {:ok, %LogsQueryInput{
        connection: connection,
        query: q || "",
        limit: l,
        facets: to_facets(fs),
        range: TimeRange.to_proto(tr),
        options: logs_options(tool, options),
      }}
    end
  end

  defp to_facets([_ | _] = facets), do: Enum.map(facets, & %LogsQueryFacet{name: &1.name, value: &1.value})
  defp to_facets(_), do: nil

  defp logs_options(%{tool: :azure}, options) do
    query_azure = Map.get(options || %{}, :azure)
    resource_id = blank_to_nil(Map.get(query_azure || %{}, :resource_id))
    %LogsOptions{azure: %AzureLogsOptions{resource_id: resource_id || ""}}
  end
  defp logs_options(_, _), do: nil

  defp facet_hint(%{tool: :cloudwatch}), do: " This tool supports facets for filtering logs, which will be transformed into an attribute filter like \"| filter {facet-name} = \"{facet-value}\"\"."
  defp facet_hint(%{tool: :datadog}), do: " This tool supports facets for filtering logs, which will be appended to the query as \"{facet-name}:{facet-value}\" (space-separated AND conditions)."
  defp facet_hint(%{tool: :splunk}), do: " This tool supports facets for filtering logs, which will be appended to the first search stage as \"{facet-name}=\"{facet-value}\"\"."
  defp facet_hint(%{tool: :loki}), do: " This tool supports facets for filtering logs, which will be merged into the LogQL label selector as \"{facet-name}=\"{facet-value}\"\"."
  defp facet_hint(%{tool: :victoria_logs}), do: " This tool supports facets for filtering logs, which will be appended to the LogsQL query as \"{facet-name}:=\"{facet-value}\"\"."
  defp facet_hint(%{tool: :elastic}), do: " Facets are exact-match term filters and are combined with AND. Use the mapped field name, typically a keyword field such as \"cluster.name.keyword\" or \"kubernetes.namespace.keyword\"."
  defp facet_hint(_), do: " Facets are not supported for this tool."

  defp query_hint(%{tool: :elastic}), do: " Elasticsearch analyzes the query against the \"message\" field only and combines its terms with OR. Use an empty query or \"*\" to match all log messages."
  defp query_hint(%{tool: :loki}), do: " An empty query uses the supplied facets as the LogQL stream selector. Without facets, it defaults to `{job=~\".+\"}`, so only streams with a nonempty `job` label are returned."
  defp query_hint(_), do: ""

  defp blank_to_nil(v) do
    case String.trim(to_string(v || "")) do
      "" -> nil
      val -> val
    end
  end
end
