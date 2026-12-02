defmodule Core.MCP.Server do
  use Anubis.Server,
    name: "Plural MCP Server",
    version: "0.2.0",
    capabilities: [:tools]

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
    with {:tool, t} when not is_nil(t) <- {:tool, @by_name[name]},
         {:ok, result} <- invoke(t, args) do
      {:reply, Response.text(Response.tool(), result), frame}
    else
      {:tool, _} ->
        {:error, Error.protocol(:invalid_params, %{message: "no tool with name #{name}"}), frame}
      # tool failures are isError results rather than protocol errors so the model can adapt
      {:error, err} ->
        {:reply, Response.error(Response.tool(), stringify(err)), frame}
    end
  end

  # several tools use bang lookups (eg get_user_by_email!), so a miss raises; anubis would
  # only report "Tool execution crashed", which gives the model nothing to act on
  defp invoke(tool, args) do
    tool.invoke(args)
  rescue
    e -> {:error, Exception.message(e)}
  end

  defp stringify(err) when is_binary(err), do: err
  defp stringify(err), do: inspect(err)
end
