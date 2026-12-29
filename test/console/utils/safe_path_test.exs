defmodule Console.Utils.SafePathTest do
  use ExUnit.Case, async: true
  alias Console.Utils.SafePath

  describe "#normalize/1" do
    test "it collapses paths that stay within their root" do
      for {path, expected} <- [{"", "."}, {".", "."}, {"/", "."}, {"/charts/", "charts"}, {"./a//b", "a/b"}, {"a/../b", "b"}],
        do: assert SafePath.normalize(path) == {:ok, expected}
    end

    test "it rejects paths that climb out" do
      for path <- ["..", "../a", "a/../../b", "/../a"],
        do: assert SafePath.normalize(path) == :error
    end
  end
end
