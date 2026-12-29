defmodule Console.Schema.RelativePathsTest do
  use ExUnit.Case, async: true
  alias Console.Schema.{PrAutomation, Service}

  test "git folders and files can't climb out of the repository" do
    assert Service.Git.changeset(%Service.Git{}, %{ref: "main", folder: "/charts", files: ["a/../b"]}).valid?
    refute Service.Git.changeset(%Service.Git{}, %{ref: "main", folder: "../charts"}).valid?
    refute Service.Git.changeset(%Service.Git{}, %{ref: "main", folder: ".", files: ["ok", "../b"]}).valid?
  end

  test "pr automation template sources can't climb out of the repository" do
    assert pra("templates/{{ context.name }}.yaml").valid?
    refute pra("../templates/a.yaml").valid?
  end

  defp pra(source) do
    PrAutomation.changeset(%PrAutomation{}, %{
      name: "test",
      connection_id: Ecto.UUID.generate(),
      creates: %{templates: [%{source: source, destination: "out"}]}
    })
  end
end
