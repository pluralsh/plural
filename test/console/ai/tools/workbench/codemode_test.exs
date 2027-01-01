defmodule Console.AI.Tools.Workbench.CodemodeTest do
  use ExUnit.Case, async: false
  use Mimic

  alias Console.AI.Tools.Workbench.Codemode
  alias Console.AI.Tool
  alias Console.AI.Tools.Workbench.{Output, OutputSchema, Scratchpad}
  alias Console.AI.Tools.Workbench.Codemode.Catalog
  alias Console.AI.Tools.Workbench.Infrastructure.RawCloudQuery
  alias Console.AI.Tools.Workbench.Integration.Slack
  alias Console.AI.Tools.Workbench.Infrastructure.Manifests
  alias Console.AI.Workbench.{FileCache, Scratch}
  alias Console.Deployments.Services
  alias Console.Schema.{Service, User, WorkbenchJob, WorkbenchTool}
  alias Console.AI.Tools.Workbench.Infrastructure.RawKubeList

  Mimic.copy(RawKubeList)

  # stands in for the ways tools return output, and for what they read from the calling process
  defmodule Probe do
    use Console.AI.Tools.Workbench.Base

    embedded_schema do
      field :mode, :string
      field :n,    :integer
    end

    def name(_), do: "probe-tool.v1"
    def description(_), do: "Probes the sandbox"
    def json_schema(_), do: %{"type" => "object", "properties" => %{"mode" => %{"type" => "string"}}}
    def output_schema(_), do: OutputSchema.object(value: :any)
    def changeset(model, attrs), do: cast(model, attrs, [:mode, :n]) |> validate_required([:mode])

    def implement(%{mode: "actor"}), do: Jason.encode(%{value: Tool.actor().email})
    def implement(%{mode: "large"}), do: Output.json(%{value: String.duplicate("x", 2 * Output.max_bytes())})
    def implement(%{mode: "text"}), do: {:ok, "No cluster found matching handle=nope"}
    def implement(%{mode: "many_logs"}),
      do: {:ok, %{content: ~s({"value": 1}), logs: Enum.map(1..600, &%{message: "line #{&1}"})}}
    def implement(%{mode: "logs", n: n}) do
      with {:ok, content} <- Jason.encode(%{value: n}),
        do: {:ok, %{content: content, logs: [%{message: "line #{n}"}]}}
    end
  end

  setup :set_mimic_global

  test "executes Python against a mounted infrastructure tool" do
    expect(RawKubeList, :implement, fn %RawKubeList{
                                        cluster: "demo",
                                        version: "v1",
                                        kind: "Pod",
                                        namespace: "default"
                                      } ->
      {:ok, %{"items" => [%{"metadata" => %{"name" => "api"}}]}}
    end)

    sandbox = %Codemode{
      tools: [%RawKubeList{}],
      policies: [],
      python: """
      resources = list_k8s_resources(
          cluster="demo",
          version="v1",
          kind="Pod",
          namespace="default",
      )
      {"names": [item["metadata"]["name"] for item in resources["items"]]}
      """
    }

    assert {:ok, result} = Codemode.implement(sandbox)
    assert Jason.decode!(result) == %{"result" => %{"names" => ["api"]}, "stdout" => ""}
  end

  test "enforces the configured memory limit" do
    python = ~s|len("x" * (150 * 1024 * 1024))|

    assert {:error, _} = Codemode.implement(%Codemode{tools: [], policies: [], python: python, max_memory: 64 * 1024 * 1024})
    assert {:ok, result} = Codemode.implement(%Codemode{tools: [], policies: [], python: python})
    assert Jason.decode!(result)["result"] == 150 * 1024 * 1024
  end

  test "new/2 applies the workbench sandbox memory" do
    workbench = %Console.Schema.Workbench{configuration: %{sandbox: %{memory: "512Mi"}}}
    job = %Console.Schema.WorkbenchJob{workbench_id: "wid", workbench: workbench}

    assert %Codemode{max_memory: 536_870_912, workbench_id: "wid", tools: []} = Codemode.new(job)

    job = %Console.Schema.WorkbenchJob{workbench_id: "wid", workbench: %Console.Schema.Workbench{}}
    assert %Codemode{max_memory: 262_144_000, policies: [:p]} = Codemode.new(job, policies: [:p])
  end

  test "truncates oversized sandbox output" do
    sandbox = %Codemode{
      tools: [],
      policies: [],
      python: ~s|"x" * 120000|
    }

    assert {:ok, output} = Codemode.implement(sandbox)
    assert byte_size(output) == Output.max_bytes()
    assert output =~ "output truncated at 50 KiB"
  end

  test "returns Python execution errors" do
    sandbox = %Codemode{
      tools: [],
      policies: [],
      python: ~s|raise ValueError("invalid sandbox input")|
    }

    assert {:error, message} = Codemode.implement(sandbox)
    assert message =~ "Failed to execute Python code"
    assert message =~ "invalid sandbox input"
  end

  test "allows writes only in scratch" do
    filename = "codemode-#{System.unique_integer([:positive])}.txt"
    host_path = Path.join(System.tmp_dir!(), filename)

    sandbox = %Codemode{
      tools: [],
      policies: [],
      python: """
      from pathlib import Path

      path = Path("/scratch/#{filename}")
      path.write_text("ephemeral")

      try:
          Path("/outside-scratch/#{filename}").write_text("not allowed")
      except PermissionError:
          outside_scratch_write_denied = True
      else:
          outside_scratch_write_denied = False

      {"scratch": path.read_text(), "outside_scratch_write_denied": outside_scratch_write_denied}
      """
    }

    assert {:ok, result} = Codemode.implement(sandbox)
    assert Jason.decode!(result) == %{
             "result" => %{"scratch" => "ephemeral", "outside_scratch_write_denied" => true},
             "stdout" => ""
           }

    refute File.exists?(host_path)
  end

  test "scratch files last for the agent's later calls, up to a limit in total" do
    assert {:ok, _} = run(~s|from pathlib import Path\nPath("/scratch/notes.txt").write_text("kept")|)
    assert run!(~s|from pathlib import Path\nPath("/scratch/notes.txt").read_text()|) == "kept"

    # another agent has its own
    assert Task.async(fn -> run!(~s|from pathlib import Path\nPath("/scratch/notes.txt").exists()|) end) |> Task.await() == false

    {:ok, dir} = Scratch.dir()
    {:ok, file} = :file.open(Path.join(dir, "big"), [:write])
    {:ok, _} = :file.position(file, 100 * 1024 * 1024)
    :ok = :file.truncate(file)
    :ok = :file.close(file)

    assert {:error, message} = run(~s|from pathlib import Path\nPath("/scratch/more.txt").write_text("too much")|)
    assert message =~ "disk write limit"
  end

  test "does not expose the host tmp dir through scratch" do
    filename = "codemode-secret-#{System.unique_integer([:positive])}.txt"
    host_path = Path.join(System.tmp_dir!(), filename)
    File.write!(host_path, "secret")
    on_exit(fn -> File.rm(host_path) end)

    sandbox = %Codemode{
      tools: [],
      policies: [],
      python: """
      from pathlib import Path

      Path("/scratch/#{filename}").exists()
      """
    }

    assert {:ok, result} = Codemode.implement(sandbox)
    assert %{"result" => false} = Jason.decode!(result)
  end

  test "does not expose unhandled os APIs" do
    sandbox = %Codemode{
      tools: [],
      policies: [],
      python: ~s|import os\nos.getenv("HOME")|
    }

    assert {:error, message} = Codemode.implement(sandbox)
    assert message =~ "'os.getenv' is not supported in this environment"
  end

  test "does not expose sys APIs" do
    sandbox = %Codemode{
      tools: [],
      policies: [],
      python: ~s|import sys\nsys.exit()|
    }

    assert {:error, message} = Codemode.implement(sandbox)
    assert message =~ "module 'sys' has no attribute 'exit'"
  end

  test "returns value errors for invalid mounted tool arguments" do
    sandbox = %Codemode{
      tools: [%RawKubeList{}],
      policies: [],
      python: ~s|list_k8s_resources("not a dictionary", "extra")|
    }

    assert {:error, message} = Codemode.implement(sandbox)
    assert message =~ "value_error"
    assert message =~ "tool arguments must be keyword arguments or a single dictionary"
  end

  test "does not expose jq on raw Kubernetes list tools" do
    refute Map.has_key?(RawKubeList.json_schema(%RawKubeList{})["properties"], "jq")
  end

  describe "calling tools" do
    test "mounts tools on a tools object, under names python can call" do
      for call <- [
        ~s|tools.probe_tool_v1(mode="logs", n=1)|,
        ~s|tools.probe_tool_v1({"mode": "logs", "n": 1})|,
        ~s|probe_tool_v1(mode="logs", n=1)|,
        ~s|import tools\ntools.probe_tool_v1(mode="logs", n=1)|,
        ~s|from tools import probe_tool_v1\nprobe_tool_v1(mode="logs", n=1)|,
        ~s|f = tools.probe_tool_v1\nf(mode="logs", n=1)|
      ], do: assert run!(call) == %{"value" => 1}
    end

    test "other imports are unaffected" do
      assert run!(~s|import json\nimport math\njson.loads("[1]")[0] + math.floor(1.5)|) == 2
      assert {:error, message} = run("import nonexistent")
      assert message =~ "nonexistent"
    end

    test "tools act as the agent's user" do
      Tool.context(user: %User{email: "someone@example.com"})
      assert run!(~s|tools.probe_tool_v1(mode="actor")|) == %{"value" => "someone@example.com"}
    end

    test "large outputs reach the script whole" do
      assert run!(~s|len(tools.probe_tool_v1(mode="large")["value"])|) == 2 * Output.max_bytes()
      {:ok, truncated} = Probe.implement(%Probe{mode: "large"})
      assert truncated =~ "output truncated"
    end

    test "problems reported as text, and invalid arguments, raise" do
      assert run!("""
      errors = []
      for mode in ["text", None]:
          try:
              tools.probe_tool_v1(mode=mode)
          except ValueError as e:
              errors.append(str(e))
      errors
      """) == [
        "Failed to execute tool: probe-tool.v1: No cluster found matching handle=nope",
        "Failed to execute tool: probe-tool.v1: mode can't be blank"
      ]
    end

    test "unknown tools point to search" do
      assert {:error, message} = run("tools.nope(a=1)")
      assert message =~ "there is no tool named 'nope'"
      assert message =~ "search("
    end

    test "passes on what tools attach for the ui" do
      assert {:ok, %{content: content, logs: logs}} =
               run(~s|[tools.probe_tool_v1(mode="logs", n=i)["value"] for i in range(3)]|)

      assert Jason.decode!(content)["result"] == [0, 1, 2]
      assert Enum.map(logs, & &1.message) == ["line 0", "line 1", "line 2"]
    end

    test "limits what a single call attaches" do
      assert {:ok, %{logs: logs}} = run(~s|tools.probe_tool_v1(mode="many_logs")["value"]|)
      assert length(logs) == 500
    end

    test "tools can use the agent's file cache" do
      service = %Service{id: Ecto.UUID.generate()}
      expect(Services, :get_service, 2, fn _ -> service end)
      # fetched once, then cached for later calls
      expect(Services, :service_files, fn _, _ -> {:ok, [%{path: "app.yaml", content: "kind: Pod"}]} end)

      python = """
      found = tools.gitops_manifests(service_id="#{service.id}", glob="*.yaml")["glob"]
      tools.gitops_manifests(service_id="#{service.id}", read=found[0])["read"]["content"]
      """

      manifests = %Manifests{user: %User{}, cache: FileCache.new()}
      assert {:ok, content} = Codemode.implement(%Codemode{tools: [manifests], policies: [], python: python})
      assert Jason.decode!(content)["result"] == "kind: Pod"
    end
  end

  describe "search" do
    test "scripts can find tools with their schemas" do
      assert [%{"name" => "probe_tool_v1", "parameters" => %{"properties" => %{"mode" => _}}, "returns" => %{"properties" => %{"value" => _}}}] =
               run!(~s|search("probes", limit=1)|)

      assert run!(~s|tools.search("probes") == search(query="probes")|)
      # calls use a python name, while saved queries need the tool's own
      assert [%{"tool_name" => "probe-tool.v1"}] = run!(~s|search("probe")|)
      assert run!(~s|search("zebra")|) == []
      assert {:error, message} = run("search(1)")
      assert message =~ "search takes a query string"
    end

    test "ranks by relevance, with exact names first" do
      slack = %WorkbenchTool{tool: :slack, name: "main"}
      catalog = Catalog.new([%RawKubeList{}, %Probe{} | Slack.Tools.expand(slack)])
      names = fn query -> Catalog.search(catalog, query, 3) |> Enum.map(& &1["name"]) end

      assert hd(names.("list kubernetes resources")) == "list_k8s_resources"
      assert hd(names.("post a slack message")) == "slack_post_message_main"
      assert hd(names.("slack_list_channels_main")) == "slack_list_channels_main"
      assert hd(names.("probe-tool.v1")) == "probe_tool_v1"
      assert length(names.("")) == 3
    end

    test "keeps names unique once they're identifiers" do
      tools = for name <- ["a-b", "a.b"], do: %Slack.PostMessage{tool: %WorkbenchTool{tool: :slack, name: name}}
      assert Catalog.new(tools) |> Enum.map(& &1.function) == ["slack_post_message_a_b", "slack_post_message_a_b_2"]
    end
  end

  describe "mount/3" do
    test "only moves structured tools into the sandbox" do
      assert [%Codemode{tools: [%Probe{}], policies: [:p]}, Scratchpad] =
               Codemode.mount([Scratchpad, %Probe{}], %WorkbenchJob{}, [:p])

      assert [%Codemode{tools: []}, Scratchpad] = Codemode.mount([Scratchpad], %WorkbenchJob{}, nil)
    end

    test "the description names tools without their schemas" do
      slack = Slack.Tools.expand(%WorkbenchTool{tool: :slack, name: "main"})
      description = Codemode.description(%Codemode{tools: [%RawKubeList{}, %RawCloudQuery{tool: %WorkbenchTool{tool: :cloud, name: "aws"}} | slack]})

      assert description =~ "**slack: main** (#{length(slack)})"
      assert description =~ "`slack_post_message_main`"
      assert description =~ "`list_k8s_resources`"
      refute description =~ ~s("properties")
      assert Codemode.description(%Codemode{tools: []}) =~ "No tools are mounted"
    end
  end

  defp run(python), do: Codemode.implement(%Codemode{tools: [%Probe{}], policies: [], python: python})

  defp run!(python) do
    case run(python) do
      {:ok, %{content: content}} -> Jason.decode!(content)["result"]
      {:ok, content} -> Jason.decode!(content)["result"]
    end
  end
end
