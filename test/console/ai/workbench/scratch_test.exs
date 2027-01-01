defmodule Console.AI.Workbench.ScratchTest do
  use ExUnit.Case, async: true

  alias Console.AI.Tools.Workbench.Output
  alias Console.AI.Workbench.Scratch

  defp saved(preview) do
    [_, path] = Regex.run(~r/saved at (\S+)\]/, preview)
    {:ok, dir} = Scratch.dir()
    {path, String.replace_prefix(path, Scratch.root(), dir)}
  end

  describe "dir/0" do
    test "is private to a process, and removed when it exits" do
      {:ok, mine} = Scratch.dir()
      assert {:ok, ^mine} = Scratch.dir()

      task = Task.async(fn ->
        {:ok, dir} = Scratch.dir()
        File.write!(Path.join(dir, "file"), "contents")
        dir
      end)
      theirs = Task.await(task)
      refute theirs == mine

      assert Console.Retrier.retry(fn -> if File.exists?(theirs), do: {:error, :exists}, else: {:ok, :gone} end, max: 20, pause: 50) == {:ok, :gone}
      assert File.dir?(mine)
    end
  end

  describe "offload/2" do
    test "leaves outputs within the limit alone" do
      content = String.duplicate("a", Output.max_bytes())
      assert Scratch.offload("tool", content) == content
    end

    test "saves larger ones in full, previewing the start and end" do
      content = "first line\n" <> String.duplicate("noise\n", 20_000) <> "last line"
      preview = Scratch.offload("http/get.it", content)

      assert byte_size(preview) < 6_000
      assert preview =~ "first line"
      assert preview =~ "last line"

      {path, host} = saved(preview)
      assert path =~ ~r"^/scratch/outputs/http_get_it-\d+\.txt$"
      assert File.read!(host) == content
    end

    test "says when the file is json, and keeps outputs of a tool apart" do
      content = Jason.encode!(Enum.to_list(1..20_000))
      {first, _} = Scratch.offload("list", content) |> saved()
      {second, _} = Scratch.offload("list", content) |> saved()

      assert String.ends_with?(first, ".json")
      refute first == second
      assert Scratch.offload("list", content) =~ "json.loads"
      # looks like json, but isn't
      assert Scratch.offload("list", "[" <> String.duplicate("a", Output.max_bytes())) =~ ".txt"
    end

    test "previews are valid text wherever they're cut" do
      for pad <- 0..3, do: assert Scratch.offload("tool", String.duplicate("a", pad) <> String.duplicate("€", 40_000)) |> String.valid?()
    end

    test "instructions are never cut" do
      content = String.duplicate("a", 2 * Output.max_bytes())
      assert Scratch.offload("workbench_skill", content) == content
    end

    test "truncates once the directory is full" do
      {:ok, dir} = Scratch.dir()
      {:ok, file} = :file.open(Path.join(dir, "big"), [:write])
      # sparse, so it takes no space
      {:ok, _} = :file.position(file, 100 * 1024 * 1024)
      :ok = :file.truncate(file)
      :ok = :file.close(file)

      assert Scratch.available(dir) == 0
      assert Scratch.offload("tool", String.duplicate("a", 2 * Output.max_bytes())) =~ "output truncated at 50 KiB"
    end
  end
end
