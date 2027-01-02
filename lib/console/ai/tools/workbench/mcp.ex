defmodule Console.AI.Tools.Workbench.MCP do
  use Console.AI.Tools.Workbench.Base
  alias Console.Schema.{WorkbenchTool}
  alias Console.AI.Workbench.MCP
  alias Console.AI.MCP.Tool

  embedded_schema do
    field :tool,        :map, virtual: true
    field :mcp_tool,    :map, virtual: true
    field :job,         :map, virtual: true
    field :input,       :map
  end

  def name(%__MODULE__{tool: %WorkbenchTool{tool: :mcp, name: name}, mcp_tool: %Tool{name: tname}}), do: "mcp_#{name}_#{tname}"
  def name(%__MODULE__{tool: %WorkbenchTool{tool: tool, name: name}, mcp_tool: %Tool{name: tname}}), do: "#{tool}_#{name}_#{tname}"

  def description(%__MODULE__{mcp_tool: %Tool{description: description}}), do: description

  def json_schema(%__MODULE__{mcp_tool: %Tool{input_schema: input_schema}}), do: input_schema

  # servers only declare an output schema for tools that return structured content
  def output_schema(%__MODULE__{mcp_tool: %Tool{output_schema: %{} = schema}}), do: schema
  def output_schema(_), do: nil

  def changeset(%__MODULE__{} = model, input) do
    model
    |> cast(%{input: input}, [:input])
    |> validate_required([:input])
  end

  def implement(%__MODULE__{tool: t, mcp_tool: %Tool{name: name, output_schema: %{}}, input: input}),
    do: MCP.invoke_structured(t, name, input)
  def implement(%__MODULE__{tool: t, mcp_tool: %Tool{name: name}, input: input}),
    do: MCP.invoke(t, name, input)
end
