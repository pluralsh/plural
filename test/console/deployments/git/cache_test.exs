defmodule Console.Deployments.Git.CacheTest do
  use ExUnit.Case, async: true
  alias Console.Deployments.{Git.Cache, Tar}
  alias Console.Schema.{GitRepository, Service}

  setup do
    {:ok, root} = Briefly.create(directory: true)
    repo = Path.join(root, "repo")
    outside = Path.join(root, "outside")
    File.mkdir_p!(Path.join(repo, "charts/app"))
    File.mkdir_p!(outside)
    File.write!(Path.join(repo, "charts/app/values.yaml"), "inside")
    File.write!(Path.join(repo, "README.md"), "readme")
    File.write!(Path.join(outside, "token"), "outside")
    File.ln_s!("charts/app", Path.join(repo, "inner"))
    File.ln_s!(outside, Path.join(repo, "outer"))

    git(repo, ["init", "-q"])
    git(repo, ["add", "."])
    git(repo, ["-c", "user.name=test", "-c", "user.email=test@example.com", "commit", "-qm", "test"])

    [repo: repo, sha: git(repo, ["rev-parse", "HEAD"])]
  end

  test "it tarballs folders, following symlinks that stay in the checkout but not ones that leave it", ctx do
    assert fetch(ctx, ".") == {:ok, %{
      "README.md" => "readme",
      "charts/app/values.yaml" => "inside",
      "inner/values.yaml" => "inside"
    }}

    for folder <- ["charts/app", "/charts/app", "./charts/app/", "inner"],
      do: assert fetch(ctx, folder) == {:ok, %{"values.yaml" => "inside"}}
  end

  test "it can tarball individual files", ctx do
    assert fetch(ctx, ".", ["README.md", "inner/values.yaml"]) == {:ok, %{"README.md" => "readme", "inner/values.yaml" => "inside"}}
  end

  test "it resolves symlinks before the parent segments after them", ctx do
    File.write!(Path.join(ctx.repo, "charts/README.md"), "charts readme")

    assert {:ok, %{"README.md" => "charts readme", "app/values.yaml" => "inside"}} = fetch(ctx, "inner/..")
    assert {:ok, files} = fetch(ctx, ".", ["inner/../README.md"])
    assert Map.values(files) == ["charts readme"]

    for folder <- ["outer/..", "outer/../repo/../outside", "inner/../../.."],
      do: assert {:error, "path " <> _} = fetch(ctx, folder)
  end

  test "it checks symlinks found within symlinked directories, and skips broken ones", ctx do
    File.ln_s!(Path.join(ctx.repo, "../outside"), Path.join(ctx.repo, "charts/app/nested"))
    File.ln_s!("missing", Path.join(ctx.repo, "charts/app/broken"))

    assert fetch(ctx, "inner") == {:ok, %{"values.yaml" => "inside"}}
    assert fetch(ctx, "charts") == {:ok, %{"app/values.yaml" => "inside"}}
  end

  test "it rejects folders and files outside of the checkout", ctx do
    for folder <- ["../outside", "charts/../../outside", "outer"],
      do: assert {:error, "path " <> _} = fetch(ctx, folder)

    for file <- ["../outside/token", "outer/token"],
      do: assert {:error, "path " <> _} = fetch(ctx, ".", ["README.md", file])
  end

  defp fetch(%{repo: repo, sha: sha}, folder, files \\ nil) do
    cache = Cache.new(%GitRepository{url: "https://example.com/repo.git", dir: repo}, :ets.new(:git_cache_test, [:set, :public]))

    with {:ok, line, _} <- Cache.fetch(cache, %Service.Git{ref: sha, folder: folder, files: files}),
         {:ok, contents} <- Tar.tar_stream(line.file),
      do: {:ok, Map.new(contents)}
  end

  defp git(dir, args) do
    {out, 0} = System.cmd("git", args, cd: dir, stderr_to_stdout: true)
    String.trim(out)
  end
end
