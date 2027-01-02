defmodule Console.AI.Workbench.EnvironmentTest do
  use Console.DataCase, async: true

  alias Console.AI.Tool
  alias Console.AI.Workbench.Environment
  alias Console.Repo
  alias Console.Schema.WorkbenchPolicy

  describe "subagents/1" do
    test "infers coding, infrastructure, observability, and integration from workbench job and tools" do
      runtime = insert(:agent_runtime)

      workbench =
        insert(:workbench,
          agent_runtime: runtime,
          configuration: %{infrastructure: %{services: true, stacks: true, kubernetes: true}}
        )

      prom_tool =
        insert(:workbench_tool,
          project: workbench.project,
          tool: :prometheus,
          name: "prom_metrics",
          categories: [:metrics],
          configuration: %{
            prometheus: %{url: "https://prom.example.com", token: "token", tenant_id: nil}
          }
        )

      http_tool =
        insert(:workbench_tool,
          project: workbench.project,
          tool: :http,
          name: "http_integration",
          configuration: %{
            http: %{
              url: "https://example.com",
              method: :get,
              input_schema: %{"type" => "object", "properties" => %{}}
            }
          }
        )

      insert(:workbench_tool_association, workbench: workbench, tool: prom_tool)
      insert(:workbench_tool_association, workbench: workbench, tool: http_tool)

      job =
        insert(:workbench_job, workbench: workbench)
        |> Repo.preload(workbench: :tools)

      assert Environment.subagents(job)
             |> MapSet.new()
             |> MapSet.equal?(
               MapSet.new([
                 :observability,
                 :monitoring,
                 :integration,
                 :coding,
                 :infrastructure
               ])
             )
    end

    test "includes self_service when configuration.infrastructure.self_service is enabled" do
      workbench = insert(:workbench, configuration: %{infrastructure: %{self_service: true}})
      job = insert(:workbench_job, workbench: workbench) |> Repo.preload(workbench: :tools)

      assert :self_service in Environment.subagents(job)
    end

    test "excludes self_service when configuration.infrastructure.self_service is absent" do
      workbench = insert(:workbench, configuration: %{infrastructure: %{services: true}})
      job = insert(:workbench_job, workbench: workbench) |> Repo.preload(workbench: :tools)

      refute :self_service in Environment.subagents(job)
    end

    test "exposes docker/oci tools on both the infrastructure and integration subagents" do
      workbench = insert(:workbench)
      docker_tool =
        insert(:workbench_tool,
          project: workbench.project,
          tool: :docker,
          name: "dockerhub",
          configuration: %{docker: %{url: "registry-1.docker.io"}}
        )

      insert(:workbench_tool_association, workbench: workbench, tool: docker_tool)

      job =
        insert(:workbench_job, workbench: workbench)
        |> Repo.preload(workbench: :tools)

      subagents = Environment.subagents(job) |> MapSet.new()
      assert MapSet.member?(subagents, :infrastructure)
      assert MapSet.member?(subagents, :integration)
      assert Environment.subagent_tool?(docker_tool, :infrastructure)
      assert Environment.subagent_tool?(docker_tool, :integration)
    end
  end

  describe "actions/1" do
    test "advertises kubernetes actions when node drain is enabled" do
      job = insert(:workbench_job, modes: %{kubernetes: %{drain: true}})
      environment = Environment.new(job, [], [])

      assert Environment.actions(environment).kubernetes
    end
  end

  describe "engine_opts/1" do
    test "agents save large tool outputs to scratch" do
      env = Environment.new(insert(:workbench_job), [], [])
      offload = Environment.engine_opts(env)[:large_output]
      assert offload.("pod_logs", String.duplicate("a", 100_000)) =~ "/scratch/outputs/pod_logs-"
    end

    test "includes the workbench's cached compiled policies" do
      workbench = insert(:workbench)
      policy = insert(:policy)

      %WorkbenchPolicy{policy_id: policy.id, workbench_id: workbench.id}
      |> WorkbenchPolicy.changeset(%{matches: %{regexes: ["^protected_tool$"]}})
      |> Repo.insert!()

      environment = Environment.new(insert(:workbench_job, workbench: workbench), [], [])

      assert [%Tool.Policy{policy_id: policy_id, regexes: [regex]}] =
               Environment.engine_opts(environment)[:policies]

      assert policy_id == policy.id
      assert Regex.match?(regex, "protected_tool")
    end

    test "uses the workbench tool model, not the agent runtime model" do
      deployment_settings(ai: %{
        enabled: true,
        provider: :openai,
        openai: %{tool_model: "default-tool-model"},
        price_sheets: [
          %{provider: :openai, model: "default-tool-model", input_price: 1.0, output_price: 2.0},
          %{provider: :anthropic, model: "claude-sonnet-4-5", input_price: 3.0, output_price: 15.0}
        ]
      })

      runtime = insert(:agent_runtime, model: %{provider: :anthropic, model: "claude-sonnet-4-5"})
      workbench = insert(:workbench, agent_runtime: runtime)
      job = insert(:workbench_job,
        workbench: workbench,
        modes: %{model: %{provider: :openai, model: "default-tool-model"}}
      ) |> Repo.preload(workbench: :agent_runtime)
      run = insert(:agent_run, runtime: runtime) |> Repo.preload(:runtime)

      engine_opts = Environment.engine_opts(job)
      assert engine_opts[:provider] == :openai
      assert engine_opts[:model] == "default-tool-model"

      assert Console.AI.ModelSelection.runtime_model(run) == %{
        provider: :anthropic,
        model: "claude-sonnet-4-5"
      }
    end
  end
end
