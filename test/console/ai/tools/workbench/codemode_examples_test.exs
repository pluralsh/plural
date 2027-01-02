defmodule Console.AI.Tools.Workbench.CodemodeExamplesTest do
  @moduledoc "Runs the scripts agents are shown as examples, since they'll copy whatever is wrong with them"
  use ExUnit.Case, async: false
  use Mimic

  alias Console.AI.Tool
  alias Console.AI.Tools.Workbench.Codemode
  alias Console.AI.Tools.Workbench.Infrastructure.{ClusterList, RawKubeGet, RawKubeList}
  alias Console.AI.Tools.Workbench.Skill, as: SkillTool
  alias Console.AI.Workbench.{Skills.Builtins, Subagents.Base}
  alias Console.Schema.WorkbenchJob

  Mimic.copy(ClusterList)
  Mimic.copy(RawKubeGet)
  Mimic.copy(RawKubeList)

  setup :set_mimic_global

  setup do
    # one cluster that works and one that doesn't
    stub(ClusterList, :implement, fn %ClusterList{} ->
      Jason.encode([%{handle: "prod", current_version: "1.33"}, %{handle: "down", current_version: nil}])
    end)

    stub(RawKubeList, :implement, fn
      %RawKubeList{cluster: "down"} -> {:ok, "No cluster found matching handle=down"}
      %RawKubeList{kind: "Pod"} -> {:ok, %{"items" => [pod("ok", "Running", 0), pod("bad", "Pending", 9), new_pod()]}}
    end)

    stub(RawKubeGet, :implement, fn %RawKubeGet{kind: "ReplicaSet", group: "apps", name: "web-1"} ->
      {:ok, %{
        "metadata" => %{"ownerReferences" => [%{"kind" => "Deployment", "name" => "web"}]},
        "spec" => %{"template" => %{"spec" => %{"containers" => [%{"image" => "web:1"}]}}}
      }}
    end)

    :ok
  end

  test "the description's examples run" do
    assert [_search, failing, _result] = Codemode.description(sandbox()) |> scripts() |> Enum.map(&run!/1)
    assert %{"count" => 2, "failing" => [%{"cluster" => "prod", "pod" => "bad"}, %{"pod" => "new"}], "errors" => %{"down" => _}} = failing
  end

  test "the scripting skill's examples run" do
    %{contents: contents} = Builtins.sandbox_scripting()
    assert [restarting, findings, pages, saved] = scripts(contents) |> Enum.map(&run!/1)

    assert %{"count" => 1, "worst" => [%{"pod" => "bad", "restarts" => 9}], "errors" => %{"down" => _}} = restarting
    assert [%{"pod" => "bad", "conditions" => ["no nodes"], "deployment" => ["web"], "images" => ["web:1"]}, %{"pod" => "new", "conditions" => []}] = findings
    assert %{"total" => 2, "by_version" => %{"1.33" => 1, "unknown" => 1}} = pages
    assert %{"pods" => 3, "phases" => %{"Running" => 1, "Pending" => 1, "unknown" => 1}} = saved
  end

  test "every agent can read the scripting skill its sandbox refers to" do
    assert Codemode.description(sandbox()) =~ "`sandbox-scripting` skill"
    job = %WorkbenchJob{}

    skill = Base.skill_knowledge_tools(job, %{}) |> Enum.find(&match?(%SkillTool{}, &1))
    assert {:ok, contents} = SkillTool.implement(%{skill | name: "sandbox-scripting"})
    assert contents == Builtins.sandbox_scripting().contents
  end

  # arguments the tools' schemas don't have would be dropped without an error
  test "examples only use arguments the tools take" do
    %{contents: contents} = Builtins.sandbox_scripting()
    params = Map.new(tools(), &{Tool.name(&1), Map.keys(Tool.json_schema(&1)["properties"])})

    for script <- scripts(Codemode.description(sandbox())) ++ scripts(contents),
        [_, name, args] <- Regex.scan(~r/tools\.(\w+)\(([^)]*)\)/, script),
        [_, arg] <- Regex.scan(~r/(\w+)=/, args) do
      assert arg in params[name]
    end
  end

  defp tools(), do: [%ClusterList{}, %RawKubeGet{}, %RawKubeList{}]

  defp sandbox(), do: Codemode.new(%WorkbenchJob{}, tools: tools(), policies: [])

  defp scripts(text), do: Regex.scan(~r/```python\n(.*?)```/s, text) |> Enum.map(&List.last/1)

  defp run!(python) do
    assert {:ok, content} = Codemode.implement(%{sandbox() | python: python})
    Jason.decode!(content)["result"]
  end

  # one that hasn't been given a status or owner
  defp new_pod(), do: %{"metadata" => %{"name" => "new", "namespace" => "web"}, "status" => nil}

  defp pod(name, phase, restarts) do
    %{
      "metadata" => %{"name" => name, "namespace" => "web", "ownerReferences" => [%{"kind" => "ReplicaSet", "name" => "web-1"}]},
      "status" => %{
        "phase" => phase,
        "conditions" => [%{"status" => "False", "message" => "no nodes"}],
        "containerStatuses" => [%{"restartCount" => restarts}]
      }
    }
  end
end
