defmodule Console.AI.Workbench.Subagents.ObservabilityTest do
  use Console.DataCase, async: false
  use Mimic
  alias Console.AI.Workbench.{Subagents, Environment}
  alias Console.AI.Tool
  alias Console.AI.Tools.Workbench.Observability.Metrics
  alias Console.Deployments.Workbenches
  alias Console.Schema.WorkbenchJobThought
  import ElasticsearchUtils

  setup :set_mimic_global

  describe "run/3" do
    test "happy path: metrics tool call then observability_result, output and metrics query set and persisted" do
      deployment_settings(
        logging: %{enabled: true, driver: :elastic, elastic: es_settings()},
        ai: %{
          enabled: true,
          provider: :openai,
          openai: %{access_token: "key"},
          vector_store: %{
            enabled: true,
            store: :elastic,
            elastic: es_vector_settings(),
          },
        }
      )

      metrics_tool_name = "workbench_observability_metrics_prom"
      metrics_query = %{"tool_name" => metrics_tool_name, "tool_args" => %{"query" => "up"}}
      sample_logs = [
        %{
          "timestamp" => "2025-02-25T12:00:01Z",
          "message" => "connection reset",
          "labels" => %{"pod" => "api-1"}
        }
      ]
      result_output = "Investigation complete. CPU usage is at 50%."

      expect_reqllm_completion(fn _, _ ->
        {:ok, "enabling tools", [
          %Tool{
            name: "python_sandbox",
            arguments: %{"python" => ~s|search("#{metrics_tool_name}", limit=1)|},
            id: "0"
          }
        ]}
      end)
      expect_reqllm_completion(fn _, _ ->
        {:ok, "querying metrics", [
          %Tool{
            name: "python_sandbox",
            arguments: %{"python" => ~s|len(tools.#{metrics_tool_name}(query="up")["series"])|},
            id: "1"
          }
        ]}
      end)
      expect(Metrics, :implement, fn %Metrics{query: "up"} ->
        samples = [%{timestamp: DateTime.utc_now(), value: 1.0}]
        {:ok, %{content: ~s({"series":[{"samples":[[1, 1.0]]}]}), series: [%{name: "up", labels: %{}, samples: samples}]}}
      end)
      expect_reqllm_completion(fn _, _ ->
        {:ok, "summarizing", [
          %Tool{
            name: "observability_result",
            arguments: %{
              "output" => result_output,
              "metrics_query" => metrics_query,
              "logs" => sample_logs
            },
            id: "2"
          }
        ]}
      end)

      workbench =
        insert(:workbench,
          configuration: %{infrastructure: %{services: true, stacks: true, kubernetes: true}}
        )

      tool =
        insert(:workbench_tool,
          tool: :prometheus,
          name: "prom",
          categories: [:metrics],
          configuration: %{
            prometheus: %{url: "https://prom.example.com", token: "token", tenant_id: nil}
          }
        )

      insert(:workbench_tool_association, workbench: workbench, tool: tool)
      job = insert(:workbench_job, workbench: workbench)
      activity = insert(:workbench_job_activity, workbench_job: job, type: :observability)

      result = Subagents.Observability.run(activity, job, Environment.new(job, [tool], []))

      assert result[:status] == :successful
      assert result[:result][:output] == result_output
      assert result[:result][:metrics_query].tool_name == metrics_tool_name
      assert result[:result][:metrics_query].tool_args == %{"query" => "up"}
      assert length(result[:result][:logs]) == 1
      [result_log] = result[:result][:logs]
      assert result_log.message == "connection reset"
      assert result_log.labels == %{"pod" => "api-1"}

      {:ok, updated} = Workbenches.update_job_activity(result, activity)
      assert updated.status == :successful
      assert updated.result.output == result_output
      assert updated.result.metrics_query.tool_name == metrics_tool_name
      assert updated.result.metrics_query.tool_args == %{"query" => "up"}
      assert length(updated.result.logs) == 1
      [persisted_log] = updated.result.logs
      assert persisted_log.message == "connection reset"
      assert persisted_log.labels == %{"pod" => "api-1"}

      thoughts =
        WorkbenchJobThought.for_activity(activity.id)
        |> WorkbenchJobThought.ordered()
        |> Repo.all()

      assert [_search, metrics_thought] = Enum.filter(thoughts, & &1.tool_name == "python_sandbox")
      assert Jason.decode!(metrics_thought.content)["result"] == 1
      assert [%{name: "up", samples: [%{value: 1.0}]}] = metrics_thought.attributes.series
      assert %{"python" => python} = metrics_thought.tool_args
      assert python =~ metrics_tool_name
      assert metrics_thought.tool_call.call_id == "1"
      assert metrics_thought.tool_call.name == "python_sandbox"
      assert metrics_thought.tool_call.arguments == metrics_thought.tool_args

      # a script can call tools of several integrations, so its thought isn't tied to one
      refute metrics_thought.tool_id

      expect_reqllm_completion(fn _, _ ->
        {:ok, "summarizing", [
          %Tool{
            name: "observability_result",
            arguments: %{
              "output" => "Invalid result",
              "metrics_query" => %{
                "tool_name" => "not_a_real_tool",
                "tool_args" => %{"query" => "up"}
              }
            },
            id: "3"
          }
        ]}
      end)
      expect_reqllm_completion(fn messages, _ ->
        assert Enum.any?(messages, fn
                 {:tool, content, _} ->
                   content =~
                     "failed to call tool: observability_result, result: {:error, \"tool not_a_real_tool not found\"}"

                 _ ->
                   false
               end)

        {:ok, "correcting the result", [
          %Tool{
            name: "observability_result",
            arguments: %{
              "output" => "Corrected result",
              "metrics_query" => metrics_query
            },
            id: "4"
          }
        ]}
      end)

      invalid_activity =
        insert(:workbench_job_activity, workbench_job: job, type: :observability)

      corrected =
        Subagents.Observability.run(
          invalid_activity,
          job,
          Environment.new(job, [tool], [])
        )

      assert corrected.status == :successful
      assert corrected.result.output == "Corrected result"
      assert corrected.result.metrics_query.tool_name == metrics_tool_name
    end
  end
end
