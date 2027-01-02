defmodule Console.AI.Workbench.Scratch do
  @moduledoc """
  The directory an agent's python sandbox mounts at `/scratch`, and where tool outputs too large for its context go.

  Each agent process gets an empty directory of its own on first use, which lasts until the process exits.  Files are then
  still there on the next sandbox call, so an agent can be given a preview of a large output and read the rest in python.
  """
  alias Console.AI.Tools.Workbench.Output

  require Logger

  @root "/scratch"
  @outputs "outputs"
  # on the node's disk, which every agent running on it shares
  @max_bytes 100 * 1024 * 1024
  @head_bytes 3 * 1024
  @tail_bytes 1024
  @key {__MODULE__, :dir}

  # instructions an agent asked to read in full, which a preview would only make it fetch twice
  @exempt ~w(workbench_skill workbench_knowledge)

  @spec root() :: binary
  def root(), do: @root

  @doc "Where saved outputs are, as scripts see it"
  @spec outputs() :: binary
  def outputs(), do: Path.join(@root, @outputs)

  @doc "The calling process's scratch directory on the host, created the first time it's needed"
  @spec dir() :: {:ok, binary} | {:error, term}
  def dir() do
    case Process.get(@key) do
      dir when is_binary(dir) -> {:ok, dir}
      _ ->
        # never the shared tmp dir, which holds git ssh keys, repo checkouts and chart caches from every project.
        # briefly removes it once this process exits
        with {:ok, dir} <- Briefly.create(directory: true) do
          Process.put(@key, dir)
          {:ok, dir}
        end
    end
  end

  @doc "How much more can be written to a scratch directory"
  @spec available(binary) :: non_neg_integer
  def available(dir), do: max(@max_bytes - usage(dir), 0)

  @doc """
  Saves a tool's output to scratch if it's too large to give the model, returning a preview that says where the rest is.
  If it can't be saved it's truncated instead.
  """
  @spec offload(binary, binary) :: binary
  def offload(name, content) when name in @exempt, do: content
  def offload(name, content) when is_binary(content) do
    case byte_size(content) > Output.max_bytes() do
      true -> save(name, content)
      _ -> content
    end
  end

  defp save(name, content) do
    with {:ok, dir} <- dir(),
         true <- byte_size(content) <= available(dir),
         file = filename(name, content),
         :ok <- File.mkdir_p(Path.join(dir, @outputs)),
         :ok <- File.write(Path.join([dir, @outputs, file]), content) do
      preview(content, Path.join(outputs(), file))
    else
      err ->
        Logger.warning("could not save the large output of #{name}: #{inspect(err)}")
        Output.truncate(content)
    end
  end

  defp filename(name, content) do
    safe = String.replace(name, ~r/[^a-zA-Z0-9_-]+/, "_") |> String.slice(0, 80)
    "#{safe}-#{System.unique_integer([:positive, :monotonic])}#{extension(content)}"
  end

  defp extension(<<c, _::binary>> = content) when c in [?{, ?[] do
    case Jason.decode(content) do
      {:ok, _} -> ".json"
      _ -> ".txt"
    end
  end
  defp extension(_), do: ".txt"

  # the end matters as much as the start for things like logs and command output
  defp preview(content, path) do
    size = byte_size(content)
    elided = size - @head_bytes - @tail_bytes

    """
    [Output too large (#{kib(size)}), so only a preview is shown. The full output is saved at #{path}]
    Don't repeat the call to see the rest. Use `python_sandbox` to #{reader(path)}, and return only the parts you need.

    Preview:
    #{binary_part(content, 0, @head_bytes) |> String.replace_invalid("")}

    ...[#{elided} bytes not shown]...

    #{binary_part(content, size - @tail_bytes, @tail_bytes) |> String.replace_invalid("")}
    """
  end

  defp reader(path) do
    case Path.extname(path) do
      ".json" -> "load it with `json.loads(Path(\"#{path}\").read_text())`"
      _ -> "search it with `Path(\"#{path}\").read_text()`"
    end
  end

  defp kib(bytes), do: "#{Float.round(bytes / 1024, 1)} KiB"

  # lstat, so a link is never followed out of the directory
  defp usage(path) do
    case File.lstat(path) do
      {:ok, %File.Stat{type: :directory}} ->
        case File.ls(path) do
          {:ok, files} -> Enum.sum_by(files, &usage(Path.join(path, &1)))
          _ -> 0
        end
      {:ok, %File.Stat{size: size}} -> size
      _ -> 0
    end
  end
end
