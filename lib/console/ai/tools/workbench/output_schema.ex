defmodule Console.AI.Tools.Workbench.OutputSchema do
  @moduledoc """
  Shorthand for the json schemas tools return from `output_schema`, the optional tool callback declaring that a tool's
  output is machine readable and what it looks like.

  Types are written as `:string`, `{:string, "description"}`, or another schema built here:

      OutputSchema.list(id: :string, tags: OutputSchema.list(name: :string, value: :string))

  Any documented field may be null, which the sandbox prompt tells the model once rather than every schema repeating it.
  """
  @type type :: atom | {atom, binary} | map

  @doc "An object with the given fields and no others"
  @spec object(keyword(type), binary | nil) :: map
  def object(fields, description \\ nil) do
    %{"type" => "object", "properties" => Map.new(fields, fn {name, type} -> {to_string(name), type(type)} end)}
    |> describe(description)
  end

  @doc "An object passed through from an external api, of which only the given fields are documented"
  @spec open(binary, keyword(type)) :: map
  def open(description, fields \\ []), do: object(fields, description) |> Map.put("additionalProperties", true)

  @doc "A list of objects when given fields, otherwise of any other type"
  @spec list(keyword(type) | type, binary | nil) :: map
  def list(items, description \\ nil)
  def list([_ | _] = fields, description), do: list(object(fields), description)
  def list(items, description), do: %{"type" => "array", "items" => type(items)} |> describe(description)

  @doc "An object whose keys aren't known ahead of time, like labels"
  @spec map(type, binary | nil) :: map
  def map(values, description \\ nil),
    do: %{"type" => "object", "additionalProperties" => type(values)} |> describe(description)

  @doc "Output that takes one of several shapes depending on the arguments"
  @spec any_of([type], binary | nil) :: map
  def any_of(types, description \\ nil), do: %{"anyOf" => Enum.map(types, &type/1)} |> describe(description)

  defp type(:any), do: %{}
  defp type({:any, description}), do: %{"description" => description}
  defp type({type, description}) when is_atom(type), do: %{"type" => "#{type}", "description" => description}
  defp type(type) when is_atom(type), do: %{"type" => "#{type}"}
  defp type(%{} = schema), do: schema

  defp describe(schema, nil), do: schema
  defp describe(schema, description), do: Map.put(schema, "description", description)
end
