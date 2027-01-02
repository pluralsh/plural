defmodule Console.AI.MCP.Tool do
  defstruct [:name, :description, :input_schema, :output_schema, annotations: %{}]

  def new(args) when is_map(args) do
    %__MODULE__{
      name: args["name"],
      description: args["description"],
      input_schema: args["inputSchema"],
      output_schema: args["outputSchema"],
      annotations: annotations(args["annotations"])
    }
  end
  def new(_), do: nil

  defp annotations(%{} = annotations), do: annotations
  defp annotations(_), do: %{}
end
