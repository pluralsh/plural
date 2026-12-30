defmodule Console.Deployments.Local.FetchWithShaTest do
  use ExUnit.Case, async: false
  alias Console.Deployments.Local.Server

  defp reader(content) do
    fn ->
      path = Briefly.create!()
      File.write!(path, content)
      Server.open(path)
    end
  end

  defp current(sha), do: fn -> {:ok, sha} end
  defp unused(), do: fn -> flunk("should have been cached") end
  defp digest(), do: Console.sha(Ecto.UUID.generate())

  test "it stores content under its own digest, not the one asked for" do
    {asked, sha, victim} = {digest(), digest(), digest()}

    {:ok, _, ^sha} = Server.fetch_with_sha(asked, current(sha), reader("attacker"))
    {:ok, _, ^sha} = Server.fetch_with_sha(sha, unused(), unused())
    {:ok, file, ^victim} = Server.fetch_with_sha(asked, current(victim), reader("victim"))

    assert File.read!(file.path || file.file) == "victim"
  end

  test "asking for an outdated digest doesn't read what's cached under the current one again" do
    {old, sha} = {digest(), digest()}

    {:ok, _, ^sha} = Server.fetch_with_sha(old, current(sha), reader("content"))
    {:ok, file, ^sha} = Server.fetch_with_sha(old, current(sha), unused())

    assert File.read!(file.path) == "content"
  end
end
