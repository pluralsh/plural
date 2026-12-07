defmodule Core.MCP.Server do
  use Anubis.Server,
    name: "Plural MCP Server",
    version: "0.2.0",
    capabilities: [:tools]

  require Logger
  alias Anubis.MCP.Error
  alias Anubis.Server.Response
  alias Anubis.Server.Component.Tool, as: MCPTool
  alias Core.MCP.Tools.{
    Account,
    AccountUsers,
    Enterprise,
    CloudConsole,
    CloudReap,
    RemoveEnterprise,
    AddOIDCBinding,
    SetupTrial,
    ListPlans,
    ModifyProPlan,
    AddDomainMapping,
    DeleteUser,
    WireSubscription
  }

  @tools [
    Account,
    AccountUsers,
    Enterprise,
    CloudConsole,
    CloudReap,
    RemoveEnterprise,
    AddOIDCBinding,
    SetupTrial,
    ListPlans,
    ModifyProPlan,
    AddDomainMapping,
    DeleteUser,
    WireSubscription
  ]
  @by_name Map.new(@tools, & {&1.name(), &1})

  # the components are built directly since anubis treats :input_schema as a peri schema,
  # and a nil validate_input would make it drop the arguments; the tools validate their own.
  @impl true
  def server_tools(tools, _frame) do
    Enum.map(@tools, & %MCPTool{
      name: &1.name(),
      description: &1.description(),
      input_schema: &1.schema(),
      validate_input: fn args -> {:ok, args} end
    }) ++ tools
  end

  @impl true
  def handle_tool_call(name, args, frame) do
    case @by_name[name] do
      nil -> {:error, Error.protocol(:invalid_params, %{message: "no tool with name #{name}"}), frame}
      tool -> {:reply, respond(name, invoke(tool, args)), frame}
    end
  end

  # tool failures are isError results rather than protocol errors so the model can adapt
  defp respond(_, {:ok, result}) when is_binary(result), do: Response.text(Response.tool(), result)
  defp respond(_, {:error, err}), do: Response.error(Response.tool(), stringify(err))
  # some tools pass through whatever their service returns on a miss (eg nil)
  defp respond(name, other) do
    Logger.error("MCP tool #{name} returned an unexpected result: #{inspect(other)}")
    Response.error(Response.tool(), "#{name} failed without a result")
  end

  # several tools use bang lookups (eg get_user_by_email!), so a miss raises; anubis would
  # only report "Tool execution crashed".  anubis logging is off, so log here, and keep
  # exception messages (which can carry sql) out of the response.
  defp invoke(tool, args) do
    tool.invoke(args)
  rescue
    e ->
      Logger.error("MCP tool #{tool.name()} raised: " <> Exception.format(:error, e, __STACKTRACE__))
      {:error, safe_message(e)}
  catch
    kind, reason ->
      Logger.error("MCP tool #{tool.name()} failed: " <> Exception.format(kind, reason, __STACKTRACE__))
      {:error, "#{tool.name()} failed unexpectedly"}
  end

  defp safe_message(%Ecto.NoResultsError{}), do: "no matching record found"
  defp safe_message(e), do: "failed with #{inspect(e.__struct__)}"

  defp stringify(err) when is_binary(err), do: err
  defp stringify(err), do: inspect(err)
end
