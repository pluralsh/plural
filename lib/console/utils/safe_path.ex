defmodule Console.Utils.SafePath do
  @moduledoc """
  Resolves user-provided paths that have to stay within a directory, eg a git checkout.
  """
  @type error :: {:error, binary}

  @doc """
  Joins a path to a directory, failing if it'd leave it through `..` or a symlink.  A leading `/` means the directory itself.
  Symlinks are resolved before any `..` following them, like the OS does, so the path isn't normalized first.
  """
  @spec join(binary, binary) :: {:ok, binary} | error
  def join(dir, path) do
    relative = String.trim_leading(path, "/")
    case Path.safe_relative(relative, dir) do
      {:ok, _} -> {:ok, Path.join(dir, relative)}
      _ -> {:error, "path #{path} is outside of the repository"}
    end
  end

  @doc """
  Collapses the `.` and `..` segments of a path, failing if it climbs above where it started.  It doesn't know about
  symlinks, so it's only for validating a path before there's a directory to check it against.
  """
  @spec normalize(binary) :: {:ok, binary} | :error
  def normalize(path) do
    Path.split(path)
    |> Enum.reduce_while([], &segment/2)
    |> case do
      :error -> :error
      [] -> {:ok, "."}
      segments -> {:ok, Enum.reverse(segments) |> Path.join()}
    end
  end

  defp segment(seg, acc) when seg in ["/", "."], do: {:cont, acc}
  defp segment("..", []), do: {:halt, :error}
  defp segment("..", [_ | rest]), do: {:cont, rest}
  defp segment(seg, acc), do: {:cont, [seg | acc]}
end
