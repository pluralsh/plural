defmodule Console.AI.Tools.Workbench.Output do
  @max_bytes 50 * 1024
  @default_hint "narrow the query or lower the limit to retrieve the remaining data"

  @untruncated {__MODULE__, :untruncated}

  def max_bytes, do: @max_bytes

  @doc """
  Runs `fun` with truncation off in this process.  A script decodes a tool's output and reduces it in code, and json cut
  off at a limit can't be decoded at all.
  """
  @spec untruncated((-> result)) :: result when result: term
  def untruncated(fun) when is_function(fun, 0) do
    Process.put(@untruncated, true)
    fun.()
  after
    Process.delete(@untruncated)
  end

  def truncate(content, hint \\ @default_hint, max_bytes \\ @max_bytes) when is_binary(content) do
    case Process.get(@untruncated) do
      true -> content
      _ -> Console.truncate(content, max_bytes, "\n\n...[output truncated at #{format_bytes(max_bytes)}; #{hint}]")
    end
  end

  def json(value, hint \\ @default_hint, max_bytes \\ @max_bytes) do
    with {:ok, content} <- Jason.encode(value), do: {:ok, truncate(content, hint, max_bytes)}
  end

  defp format_bytes(51_200), do: "50 KiB"
  defp format_bytes(bytes), do: "#{bytes} bytes"
end
