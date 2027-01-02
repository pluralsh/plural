defmodule Console.AI.Tools.Workbench.Codemode.Catalog do
  @moduledoc """
  The tools mounted in a python sandbox, and the search scripts use to find them.

  Schemas are kept out of the sandbox's own description, since with many integrations they'd dominate the context of every
  request.  The description only carries `summary/1`, and a script calls `search` for the schemas it actually needs.
  """
  alias Console.AI.Tool
  alias Console.Schema.WorkbenchTool

  @type entry :: %{tool: term, function: binary, group: binary}
  @type t :: [entry]

  # names `tools` defines itself, which a tool can't take
  @reserved ~w(search)

  @max_names 12
  @max_results 25

  # bm25 parameters, and how much a term is worth in each field
  @k1 1.2
  @b 0.75
  @weights %{name: 3.0, group: 1.5, description: 1.0, parameters: 0.5}

  @doc "Indexes tools under the python identifier they're callable by"
  @spec new([term]) :: t
  def new(tools) do
    {entries, _} =
      Enum.uniq_by(tools || [], &Tool.name/1)
      |> Enum.map_reduce(MapSet.new(@reserved), fn tool, taken ->
        function = Tool.name(tool) |> identifier() |> unique(taken)
        {%{tool: tool, function: function, group: group(tool)}, MapSet.put(taken, function)}
      end)

    entries
  end

  @doc "The names of the mounted functions by the integration they come from, abbreviating large ones"
  @spec summary(t) :: [%{group: binary, count: integer, names: [binary], more: integer}]
  def summary(entries) do
    Enum.group_by(entries, & &1.group, & &1.function)
    |> Enum.sort()
    |> Enum.map(fn {group, names} ->
      {shown, rest} = Enum.sort(names) |> Enum.split(@max_names)
      %{group: group, count: length(names), names: shown, more: length(rest)}
    end)
  end

  @doc """
  Ranks entries against a query, best first.  A tool's exact name always ranks first, so `search("name")` also looks up a
  known tool, and a blank query lists tools in order.
  """
  @spec search(t, binary, integer) :: [map]
  def search(entries, query, limit) do
    limit = limit |> max(1) |> min(@max_results)

    case terms(query) do
      [] -> entries
      terms -> rank(entries, Enum.uniq(terms), String.trim(query))
    end
    |> Enum.take(limit)
    |> Enum.map(&document/1)
  end

  @doc "What a script sees for a tool"
  @spec document(entry) :: map
  def document(%{tool: tool, function: function}) do
    %{
      "name" => function,
      "description" => Tool.description(tool),
      "parameters" => Tool.json_schema(tool),
      "returns" => Tool.output_schema(tool)
    }
    |> put_tool_name(Tool.name(tool), function)
  end

  # queries saved for dashboards, monitors and results refer to tools by their own name, so a script needs to know it
  # when it isn't the one it calls
  defp put_tool_name(doc, name, name), do: doc
  defp put_tool_name(doc, name, _), do: Map.put(doc, "tool_name", name)

  defp rank(entries, terms, query) do
    docs = Enum.map(entries, &{&1, index(&1)})
    count = length(docs)
    average = Enum.sum_by(docs, fn {_, {_, size}} -> size end) / max(count, 1)
    idf = Map.new(terms, fn term ->
      matching = Enum.count(docs, fn {_, {weights, _}} -> is_map_key(weights, term) end)
      {term, :math.log(1 + (count - matching + 0.5) / (matching + 0.5))}
    end)

    Enum.map(docs, fn {entry, doc} -> {entry, score(entry, doc, idf, average, query)} end)
    |> Enum.filter(fn {_, score} -> score > 0 end)
    |> Enum.sort_by(&elem(&1, 1), :desc)
    |> Enum.map(&elem(&1, 0))
  end

  # an exact name outranks any bm25 score
  defp score(%{function: name}, _, _, _, name), do: 1_000_000
  defp score(%{tool: tool}, {weights, size}, idf, average, query) do
    case Tool.name(tool) do
      ^query -> 1_000_000
      _ ->
        Enum.sum_by(idf, fn {term, idf} ->
          tf = Map.get(weights, term, 0)
          idf * tf * (@k1 + 1) / (tf + @k1 * (1 - @b + @b * size / average))
        end)
    end
  end

  # the weighted frequency of each term across a tool's fields, and their total
  defp index(%{tool: tool, function: function, group: group}) do
    weights =
      [
        name: function,
        group: group,
        description: Tool.description(tool),
        parameters: parameters(Tool.json_schema(tool))
      ]
      |> Enum.reduce(%{}, fn {field, text}, acc ->
        Enum.reduce(terms(text), acc, &Map.update(&2, &1, @weights[field], fn w -> w + @weights[field] end))
      end)

    {weights, Enum.sum(Map.values(weights))}
  end

  defp parameters(%{"properties" => %{} = properties}), do: Map.keys(properties) |> Enum.join(" ")
  defp parameters(_), do: ""

  defp terms(text) when is_binary(text) do
    String.replace(text, ~r/([a-z0-9])([A-Z])/, "\\1 \\2")
    |> String.downcase()
    |> String.split(~r/[^a-z0-9]+/, trim: true)
    |> Enum.map(&singular/1)
  end
  defp terms(_), do: []

  # enough stemming for "list pods" to find a tool that lists a pod
  defp singular(term) when byte_size(term) > 3, do: String.replace(term, ~r/(?<![su])s$/, "")
  defp singular(term), do: term

  defp identifier(name) do
    case String.replace(name, ~r/[^a-zA-Z0-9_]/, "_") do
      <<digit, _::binary>> = name when digit in ?0..?9 -> "_" <> name
      name -> name
    end
  end

  defp unique(name, taken, n \\ 1) do
    candidate = if n == 1, do: name, else: "#{name}_#{n}"
    case MapSet.member?(taken, candidate) do
      true -> unique(name, taken, n + 1)
      false -> candidate
    end
  end

  defp group(%{tool: %WorkbenchTool{tool: type, name: name}}), do: "#{type}: #{name}"
  defp group(_), do: "plural"
end
