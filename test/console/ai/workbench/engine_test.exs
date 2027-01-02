defmodule Console.AI.Workbench.EngineTest do
  use Console.DataCase, async: false
  use Mimic
  alias Console.AI.Workbench.{Activity, Engine, Heartbeat, Skills, Subagents}
  alias Console.AI.Tool
  alias Console.Deployments.{Clusters, Workbenches}
  alias Console.PubSub.Consumers.Recurse
  import ElasticsearchUtils
  require Record

  Record.defrecord(
    :otel_span,
    Record.extract(:span, from_lib: "opentelemetry/include/otel_span.hrl")
  )

  setup :set_mimic_global

  describe "new/1" do
    test "reuses an already started heartbeat instead of failing the job" do
      workbench = insert(:workbench)
      job = insert(:workbench_job, workbench: workbench, status: :running)

      {:ok, pid} = Heartbeat.start_link(job)
      Process.unlink(pid)

      on_exit(fn ->
        if Process.alive?(pid), do: GenServer.stop(pid, :normal)
      end)

      {:ok, engine} = Engine.new(job)

      assert engine.job.id == job.id
      assert Process.alive?(pid)
      refute refetch(job).status == :failed
      refute refetch(job).error
    end

    test "retries loading skills while the git agent is bootstrapping" do
      workbench = insert(:workbench)
      job = insert(:workbench_job, workbench: workbench, status: :running)
      Process.put(:skill_load_attempts, 0)

      expect(Skills, :skills, 2, fn _ ->
        attempts = Process.get(:skill_load_attempts) + 1
        Process.put(:skill_load_attempts, attempts)

        if attempts == 1,
          do: {:error, :agent_bootstrapping},
          else: {:ok, []}
      end)

      assert {:ok, engine} = Engine.new(job)
      assert engine.job.id == job.id
      assert Process.get(:skill_load_attempts) == 2
      refute refetch(job).status == :failed
    end

    test "formats rpc errors when loading workbench skills fails" do
      workbench = insert(:workbench)
      job = insert(:workbench_job, workbench: workbench, status: :running)

      expect(Skills, :skills, fn _ -> {:error, {:rpc, :noconnection}} end)

      assert {:error, {:rpc, :noconnection}} = Engine.new(job)

      assert %{status: :failed, error: error} = refetch(job)
      assert error == "Error loading workbench environment: Git or Helm agent request failed"
    end

    test "starts MCP clients before indexing workbench tools" do
      server = insert(:mcp_server, name: "example", url: "http://localhost:3001/mcp", protocol: :streamable_http)
      workbench = insert(:workbench)
      tool = insert(:workbench_tool, tool: :mcp, name: "example", mcp_server: server)
      insert(:workbench_tool_association, workbench: workbench, tool: tool)
      job = insert(:workbench_job, workbench: workbench)

      expect(Console.AI.Workbench.MCP, :expand_tools, fn tools, found_job ->
        found = Enum.find(tools, & &1.id == tool.id)
        assert found
        assert found_job.id == job.id
        assert is_pid(GenServer.whereis(Console.AI.Workbench.MCP.Clients.name(found)))
        []
      end)

      {:ok, engine} = Engine.new(job)
      assert engine.job.id == job.id
    end

    test "returns an error if the job is not valid" do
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

      expect_reqllm_completion(fn _, opts ->
        assert opts[:preface] =~ "Background knowledge is often stale"
        assert opts[:preface] =~ "Gather current facts"

        {:ok, "make notes", [
          %Tool{
            id: "2",
            name: "workbench_notes",
            arguments: %{"status" => %{working_theory: "working theory"}, "summary" => "make notes"}
          }
        ]}
      end)

      expect_reqllm_completion(fn _, _ ->
        {:ok, "try infrastructure", [
          %Tool{
            id: "3",
            name: "workbench_subagent",
            arguments: %{"prompt" => "try infrastructure", "subagent" => "infrastructure"}
          }
        ]}
      end)

      expect_reqllm_completion(fn _, _ -> {:ok, "need more information"} end)

      expect(Subagents.Infrastructure, :run, fn _, _, _ -> %{status: :successful, result: %{output: "infrastructure result"}} end)

      expect_reqllm_completion(fn _, _ ->
        {:ok, "complete with invalid metadata", [
          %Tool{
            id: "invalid-complete",
            name: "workbench_complete",
            arguments: %{
              "conclusion" => "complete",
              "todos" => [%{name: "todo 1", description: "todo 1", done: true}],
              "metrics_query" => %{
                "tool_name" => "not_a_real_tool",
                "tool_args" => %{"query" => "up"}
              }
            }
          }
        ]}
      end)

      expect_reqllm_completion(fn messages, _ ->
        assert Enum.any?(messages, fn
                 {:tool, content, _} ->
                   content =~
                     "failed to call tool: workbench_complete, result: {:error, \"tool not_a_real_tool not found\"}"

                 _ ->
                   false
               end)

        {:ok, "complete", [
          %Tool{
            name: "workbench_complete",
            arguments: %{
              "conclusion" => "complete",
              "todos" => [%{name: "todo 1", description: "todo 1", done: true}],
              "logs" => [
                %{
                  "timestamp" => "2025-02-25T12:00:00Z",
                  "message" => "shutdown complete",
                  "labels" => %{"service" => "worker"}
                }
              ]
            }
          }
        ]}
      end)

      workbench = insert(:workbench, configuration: %{infrastructure: %{services: true, stacks: true, kubernetes: true}})
      job = insert(:workbench_job, workbench: workbench)

      {:ok, engine} = Engine.new(job)
      {{:ok, result}, spans} =
        capture_workbench_spans(fn -> Engine.run(engine) end)

      result = Console.Repo.preload(result, :result)
      assert result.status == :successful
      assert result.result.conclusion == "complete"
      assert result.result.metadata
      assert [log] = result.result.metadata.logs
      assert log.message == "shutdown complete"
      assert log.labels == %{"service" => "worker"}

      activities = Console.Repo.all(Console.Schema.WorkbenchJobActivity)
      memo = Enum.find(activities, & &1.type == :memo)
      assert memo.prompt == "make notes"
      assert memo.tool_call.name == "workbench_notes"

      infra = Enum.find(activities, & &1.type == :infrastructure)
      assert infra.prompt == "try infrastructure"
      assert infra.tool_call.name == "workbench_subagent"

      run_span = Enum.find(spans, &(otel_span(&1, :name) == "workbench.run"))
      notes_span = Enum.find(spans, &(otel_span(&1, :name) == "workbench.activity.notes"))

      subagent_span =
        Enum.find(spans, &(otel_span(&1, :name) == "workbench.activity.subagent.infrastructure"))

      assert run_span
      assert notes_span
      assert subagent_span

      job_id = job.id

      assert %{
               "workbench.job.id" => ^job_id,
               "workbench.job.type" => "job"
             } = run_span |> otel_span(:attributes) |> :otel_attributes.map()

      assert %{
               "workbench.job.id" => ^job_id,
               "workbench.activity.kind" => "notes"
             } = notes_span |> otel_span(:attributes) |> :otel_attributes.map()

      assert %{
               "workbench.job.id" => ^job_id,
               "workbench.activity.kind" => "subagent",
               "workbench.subagent" => "infrastructure"
             } = subagent_span |> otel_span(:attributes) |> :otel_attributes.map()

      Enum.each([notes_span, subagent_span], fn span ->
        assert otel_span(span, :trace_id) == otel_span(run_span, :trace_id)
        assert otel_span(span, :parent_span_id) == otel_span(run_span, :span_id)
        assert is_integer(otel_span(span, :start_time))
        assert is_integer(otel_span(span, :end_time))
      end)
    end

    test "hydrates the initial ReqLLM context from persisted activities" do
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

      expect_reqllm_completion(fn messages, _ ->
        assert Enum.count(messages, &match?({:user, "original objective"}, &1)) == 1

        assert Enum.any?(messages, fn
                 {:tool, content, %{call_id: "prior-call"}} ->
                   content =~ "prior result"

                 _ ->
                   false
               end)

        {:ok, "complete", [
          %Tool{
            name: "workbench_complete",
            arguments: %{
              "conclusion" => "complete",
              "todos" => [%{name: "done", description: "done", done: true}]
            }
          }
        ]}
      end)

      workbench = insert(:workbench)
      job = insert(:workbench_job, workbench: workbench, prompt: "original objective")

      assert {:ok, _activity} =
               Workbenches.create_job_activity(
                 %{
                   type: :observability,
                   status: :successful,
                   prompt: "investigate",
                   result: %{output: "prior result"},
                   tool_call: %{
                     call_id: "prior-call",
                     name: "workbench_subagent",
                     arguments: %{"prompt" => "investigate"}
                   }
                 },
                 job
               )

      {:ok, engine} = Engine.new(job)
      assert {:ok, result} = Engine.run(engine)
      assert result.status == :successful
    end

    test "refreshes the job after memos before running subagents from the same response" do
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

      expect_reqllm_completion(fn _, _ ->
        {:ok, "update the objective and investigate", [
          %Tool{
            id: "memo",
            name: "workbench_notes",
            arguments: %{
              "status" => %{"objective" => "refreshed objective"},
              "summary" => "focus the investigation"
            }
          },
          %Tool{
            id: "subagent",
            name: "workbench_subagent",
            arguments: %{"prompt" => "investigate", "subagent" => "infrastructure"}
          }
        ]}
      end)

      expect(Subagents.Infrastructure, :run, fn _, job, _ ->
        assert Console.Schema.WorkbenchJob.objective(job) == "refreshed objective"
        %{status: :successful, result: %{output: "infrastructure result"}}
      end)

      expect_reqllm_completion(fn messages, _ ->
        assert Enum.count(messages, fn
                 {:tool, _, %{call_id: "memo", name: "workbench_notes"}} -> true
                 _ -> false
               end) == 1

        assert Enum.count(messages, fn
                 {:tool, _, %{call_id: "subagent", name: "workbench_subagent"}} -> true
                 _ -> false
               end) == 1

        assert {:tool, memo_result, %{call_id: "memo"}} =
                 Enum.find(messages, fn
                   {:tool, _, %{call_id: "memo"}} -> true
                   _ -> false
                 end)

        refute memo_result =~ "failed to run activity"
        assert memo_result =~ "Recorded notes of progress done so far"

        {:ok, "complete", [
          %Tool{
            name: "workbench_complete",
            arguments: %{
              "conclusion" => "complete",
              "todos" => [%{name: "todo 1", description: "todo 1", done: true}]
            }
          }
        ]}
      end)

      workbench = insert(:workbench, configuration: %{infrastructure: %{services: true, stacks: true, kubernetes: true}})
      job = insert(:workbench_job, workbench: workbench)

      {:ok, engine} = Engine.new(job)
      assert {:ok, result} = Engine.run(engine)
      assert result.status == :successful
    end

    test "runs a skill job with a referenced job without crashing" do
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

      expect_reqllm_completion(fn _, opts ->
        assert opts[:preface] =~ "Evaluation summary from feedback"
        assert opts[:preface] =~ "Prompt feedback"
        assert opts[:preface] =~ "Conclusion feedback"
        assert opts[:preface] =~ "Logic feedback"

        {:ok, "make notes", [
          %Tool{
            id: "2",
            name: "workbench_notes",
            arguments: %{"status" => %{working_theory: "working theory"}, "summary" => "make notes"}
          }
        ]}
      end)

      expect_reqllm_completion(fn _, _ ->
        {:ok, "try infrastructure", [
          %Tool{
            id: "3",
            name: "workbench_subagent",
            arguments: %{"prompt" => "try infrastructure", "subagent" => "infrastructure"}
          }
        ]}
      end)

      expect_reqllm_completion(fn _, _ -> {:ok, "need more information"} end)

      expect(Subagents.Infrastructure, :run, fn _, _, _ -> %{status: :successful, result: %{output: "infrastructure result"}} end)

      expect_reqllm_completion(fn _, _ ->
        {:ok, "complete", [
          %Tool{
            name: "workbench_complete",
            arguments: %{
              "conclusion" => "complete",
              "todos" => [%{name: "todo 1", description: "todo 1", done: true}]
            }
          }
        ]}
      end)

      workbench = insert(:workbench, configuration: %{infrastructure: %{services: true, stacks: true, kubernetes: true}})
      referenced_job = insert(:workbench_job, workbench: workbench)
      eval = insert(:workbench_eval, workbench: workbench)

      insert(:workbench_eval_result,
        workbench_eval: eval,
        workbench_job: referenced_job,
        feedback: %{
          summary: "Evaluation summary from feedback",
          prompt: "Prompt feedback",
          result: "Conclusion feedback",
          logic: "Logic feedback"
        }
      )

      job = insert(:workbench_job, workbench: workbench, type: :skill, referenced_job: referenced_job)

      {:ok, engine} = Engine.new(job)
      {:ok, result} = Engine.run(engine)

      assert result.status == :successful
      assert result.result.conclusion == "complete"
    end

    test "unlocks verify subagent after a successful action activity" do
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

      expect_reqllm_completion(fn _, _ ->
        {:ok, "call function", [
          %Tool{
            id: "1",
            name: "http_function_call_example_http_function",
            arguments: %{
              "input" => %{},
              "explanation" => "Check that the configured HTTP function is reachable."
            }
          }
        ]}
      end)

      expect_reqllm_completion(fn _, opts ->
        subagent_tool = Enum.find(opts[:plural], &(Tool.name(&1) == "workbench_subagent"))
        subagents = get_in(Tool.json_schema(subagent_tool), ["properties", "subagent", "enum"])

        assert :verify in subagents

        {:ok, "complete", [
          %Tool{
            name: "workbench_complete",
            arguments: %{
              "conclusion" => "complete",
              "todos" => [%{name: "todo 1", description: "todo 1", done: true}]
            }
          }
        ]}
      end)

      project = insert(:project)
      workbench = insert(:workbench, project: project)

      tool =
        insert(:workbench_tool,
          project: project,
          tool: :http,
          categories: [:function],
          name: "example_http_function",
          configuration: %{
            http: %{
              url: "http://127.0.0.1:1",
              method: :get,
              function: true,
              input_schema: %{"type" => "object", "properties" => %{}, "required" => []}
            }
          }
        )

      insert(:workbench_tool_association, workbench: workbench, tool: tool)
      job = insert(:workbench_job, workbench: workbench)

      {:ok, engine} = Engine.new(job)
      {:ok, result} = Engine.run(engine)

      assert result.status == :successful
    end

    test "spawns coding agents directly and resolves their activities once the run completes" do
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

      me = self()

      expect_reqllm_completion(fn _, opts ->
        names = Enum.map(opts[:plural], &Tool.name/1)
        assert "workbench_coding_agent" in names
        refute "pull_requests" in names
        sandbox = Enum.find(opts[:plural], &(Tool.name(&1) == "python_sandbox"))
        assert "pull_requests" in Console.AI.Tools.Workbench.Codemode.tool_names(sandbox)

        subagent_tool = Enum.find(opts[:plural], &(Tool.name(&1) == "workbench_subagent"))
        refute :coding in get_in(Tool.json_schema(subagent_tool), ["properties", "subagent", "enum"])

        {:ok, "fix the bug", [
          %Tool{
            id: "coding-1",
            name: "workbench_coding_agent",
            arguments: %{
              "mode" => "write",
              "repository" => "https://github.com/pluralsh/console.git",
              "prompt" => "fix the bug"
            }
          }
        ]}
      end)

      expect_reqllm_completion(fn messages, _ ->
        send(me, {:coding_result, Enum.find(messages, &match?({:tool, _, %{call_id: "coding-1"}}, &1))})

        {:ok, "complete", [
          %Tool{
            name: "workbench_complete",
            arguments: %{
              "conclusion" => "complete",
              "todos" => [%{name: "fix", description: "fix", done: true}]
            }
          }
        ]}
      end)

      runtime = insert(:agent_runtime)
      workbench = insert(:workbench, agent_runtime: runtime)
      job = insert(:workbench_job, workbench: workbench, user: admin_user())

      spawn_link(fn ->
        {:ok, engine} = Engine.new(job)
        send(me, {:result, Engine.run(engine)})
      end)

      activity = wait_for_coding_activity(job.id)
      run = Repo.get!(Console.Schema.AgentRun, activity.agent_run_id)
      wait_for_run_subscriber(run.id)

      pr = insert(:pull_request, agent_run: run, url: "https://github.com/pluralsh/console/pull/1234")
      {:ok, run} = update_record(run, %{status: :successful})
      Recurse.handle_event(%Console.PubSub.AgentRunUpdated{item: run})

      assert_receive {:coding_result, {:tool, content, _}}, :timer.seconds(20)
      assert content =~ pr.url

      assert_receive {:result, {:ok, result}}, :timer.seconds(20)
      assert result.status == :successful

      activity = refetch(activity)
      assert activity.status == :successful
      assert activity.type == :coding
      assert activity.agent_run_id == run.id
      assert activity.tool_call.name == "workbench_coding_agent"
      assert activity.result.output =~ pr.url
    end

    test "reattaches to in-flight coding agent runs when the engine restarts" do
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

      me = self()

      expect_reqllm_completion(fn messages, _ ->
        send(me, {:coding_result, Enum.find(messages, &match?({:tool, _, %{call_id: "coding-1"}}, &1))})

        {:ok, "complete", [
          %Tool{
            name: "workbench_complete",
            arguments: %{
              "conclusion" => "complete",
              "todos" => [%{name: "fix", description: "fix", done: true}]
            }
          }
        ]}
      end)

      runtime = insert(:agent_runtime)
      workbench = insert(:workbench, agent_runtime: runtime)
      job = insert(:workbench_job, workbench: workbench, user: admin_user())
      run = insert(:agent_run, runtime: runtime, mode: :analyze, status: :running)

      {:ok, activity} =
        Workbenches.create_job_activity(%{
          type: :coding,
          status: :pending,
          prompt: "analyze the bug",
          tool_call: %{call_id: "coding-1", name: "workbench_coding_agent", arguments: %{}}
        }, job)
      {:ok, activity} = Workbenches.associate_agent_run(activity, run.id)

      spawn_link(fn ->
        {:ok, engine} = Engine.new(job)
        send(me, {:result, Engine.run(engine)})
      end)

      wait_for_run_subscriber(run.id)
      {:ok, run} = update_record(run, %{status: :successful, analysis: %{summary: "found it", analysis: "the bug is in foo.ex"}})
      Recurse.handle_event(%Console.PubSub.AgentRunUpdated{item: run})

      assert_receive {:coding_result, {:tool, content, _}}, :timer.seconds(20)
      assert content =~ "the bug is in foo.ex"

      assert_receive {:result, {:ok, %{status: :successful}}}, :timer.seconds(20)
      assert refetch(activity).status == :successful
    end

    test "dispatches canvas_subagent tool calls, persists the canvas activity, and completes the job" do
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

      expect_reqllm_completion(fn _, _ ->
        {:ok, "build a dashboard", [
          %Tool{
            id: "1",
            name: "canvas_subagent",
            arguments: %{"prompt" => "build a dashboard summarizing /ping 500s"}
          }
        ]}
      end)

      expect(Subagents.Canvas, :run, fn _, _, _ -> "canvas subagent result" end)

      expect_reqllm_completion(fn _, _ ->
        {:ok, "complete", [
          %Tool{
            name: "workbench_complete",
            arguments: %{
              "conclusion" => "complete",
              "todos" => [%{name: "todo 1", description: "todo 1", done: true}]
            }
          }
        ]}
      end)

      workbench = insert(:workbench, configuration: %{infrastructure: %{services: true, stacks: true, kubernetes: true}})
      job = insert(:workbench_job, workbench: workbench)

      {:ok, engine} = Engine.new(job)
      {:ok, result} = Engine.run(engine)

      assert result.status == :successful, "job should terminate when Complete is hit, not hang in :running"

      activities = Console.Repo.all(Console.Schema.WorkbenchJobActivity)
      canvas = Enum.find(activities, & &1.type == :canvas)
      assert canvas, "expected a canvas activity to be created"
      assert canvas.status == :successful, "canvas activity should be marked :successful, not left :pending"
      assert canvas.prompt == "build a dashboard summarizing /ping 500s"
      assert canvas.tool_call.name == "canvas_subagent"
      assert canvas.result.output == "canvas subagent result"
    end

    test "safely handles canvas calls when the job.result association hasn't been loaded" do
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

      expect_reqllm_completion(fn _, _ ->
        {:ok, "build a dashboard", [
          %Tool{id: "1", name: "canvas_subagent", arguments: %{"prompt" => "go"}}
        ]}
      end)

      expect(Subagents.Canvas, :run, fn _, _, _ -> "ok" end)

      expect_reqllm_completion(fn _, _ ->
        {:ok, "complete", [
          %Tool{
            name: "workbench_complete",
            arguments: %{
              "conclusion" => "done",
              "todos" => [%{name: "t", description: "t", done: true}]
            }
          }
        ]}
      end)

      workbench = insert(:workbench, configuration: %{infrastructure: %{services: true, stacks: true, kubernetes: true}})
      # simulate a raw job handed to Engine.new/1 without :result preloaded —
      # the KeyError regression was triggered by `job.result.canvas` against
      # %Ecto.Association.NotLoaded{}.
      job =
        insert(:workbench_job, workbench: workbench)
        |> Map.put(:result, %Ecto.Association.NotLoaded{
          __field__: :result,
          __owner__: Console.Schema.WorkbenchJob,
          __cardinality__: :one
        })

      {:ok, engine} = Engine.new(job)
      {:ok, result} = Engine.run(engine)

      assert result.status == :successful
    end

    test "auto-approves a kubernetes update when OPA policy approves and invokes the request" do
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

      cluster = insert(:cluster, handle: "policy-approved-cluster")
      user = insert(:user)
      project = insert(:project, read_bindings: [%{user_id: user.id}])
      workbench = insert(:workbench, project: project)

      policy =
        insert(:policy,
          project: project,
          policy: """
          package plrl.workbench

          sample := 0

          approve[{"reason": "production updates are safe"}] if {
            input.tool_name == "update_k8s_resource"
            input.tool.namespace == "production"
          }
          """
        )

      insert(:workbench_policy,
        workbench: workbench,
        policy: policy,
        matches: %{regexes: ["^update_k8s_resource$"]}
      )

      arguments = %{
        "cluster" => cluster.handle,
        "group" => "apps",
        "version" => "v1",
        "kind" => "Deployment",
        "name" => "api",
        "namespace" => "production",
        "explanation" => "Update the api deployment.",
        "json" =>
          Jason.encode!(%{
            apiVersion: "apps/v1",
            kind: "Deployment",
            metadata: %{name: "api", namespace: "production"}
          })
      }

      expect_reqllm_completion(fn _, opts ->
        assert Enum.any?(opts[:plural], &(Tool.name(&1) == "update_k8s_resource"))

        {:ok, "update deployment", [
          %Tool{
            id: "kube-update-1",
            name: "update_k8s_resource",
            arguments: arguments
          }
        ]}
      end)

      expect_reqllm_completion(fn messages, _ ->
        assert Enum.any?(messages, fn
          {:tool, content, %{call_id: "kube-update-1"}} -> !(content =~ "produced no result")
          _ -> false
        end)

        {:ok, "complete", [
          %Tool{
            name: "workbench_complete",
            arguments: %{
              "conclusion" => "deployment updated",
              "todos" => [
                %{name: "update deployment", description: "update deployment", done: true}
              ]
            }
          }
        ]}
      end)

      expect(Clusters, :api_discovery, fn fetched_cluster ->
        assert fetched_cluster.id == cluster.id
        %{{"apps", "v1", "Deployment"} => "deployments"}
      end)

      expect(Kazan, :run, fn %Kazan.Request{} = request, opts ->
        assert request.method == "put"
        assert request.path == "/apis/apps/v1/namespaces/production/deployments/api"
        assert request.content_type == "application/json"
        assert request.query_params == %{}
        assert Jason.decode!(request.body) == %{
                 "apiVersion" => "apps/v1",
                 "kind" => "Deployment",
                 "metadata" => %{"name" => "api", "namespace" => "production"}
               }
        assert %Kazan.Server{} = opts[:server]

        {:ok, %{"kind" => "Deployment", "metadata" => %{"name" => "api"}}}
      end)

      expect(Activity, :await_activity, fn activity ->
        assert activity.status == :successful
        {:ok, activity}
      end)

      job =
        insert(:workbench_job,
          workbench: workbench,
          user: user,
          modes: %{kubernetes: %{update: true}}
        )

      {:ok, engine} = Engine.new(job)
      assert {:ok, result} = Engine.run(engine)
      assert result.status == :successful
      assert result.result.conclusion == "deployment updated"

      activity =
        Console.Repo.get_by!(Console.Schema.WorkbenchJobActivity,
          workbench_job_id: job.id,
          type: :kubernetes
        )

      assert activity.status == :successful
      assert activity.result.auto_approve
      assert activity.result.approval_reason =~ "production updates are safe"
      assert Jason.decode!(activity.result.output) == %{
               "kind" => "Deployment",
               "metadata" => %{"name" => "api"}
             }
    end

    test "creates and polls an exec activity until it is approved" do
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

      cluster = insert(:cluster, handle: "exec-activity-cluster")

      expect_reqllm_completion(fn _, opts ->
        assert Enum.any?(opts[:plural], &(Tool.name(&1) == "exec_k8s_pod"))

        {:ok, "inspect the pod", [
          %Tool{
            id: "exec-1",
            name: "exec_k8s_pod",
            arguments: %{
              "cluster" => cluster.handle,
              "namespace" => "default",
              "pod" => "api-0",
              "container" => "api",
              "command" => "cat /etc/hostname",
              "explanation" => "Inspect the pod hostname."
            }
          }
        ]}
      end)

      expect_reqllm_completion(fn messages, _ ->
        assert Enum.any?(messages, fn
          {:tool, content, %{call_id: "exec-1"}} -> !(content =~ "produced no result")
          _ -> false
        end)

        {:ok, "complete", [
          %Tool{
            name: "workbench_complete",
            arguments: %{
              "conclusion" => "hostname inspected",
              "todos" => [%{name: "inspect pod", description: "inspect pod", done: true}]
            }
          }
        ]}
      end)

      workbench = insert(:workbench)
      job = insert(:workbench_job, workbench: workbench, modes: %{kubernetes: %{exec: true}})

      {:ok, engine} = Engine.new(job)
      assert engine.job.modes.kubernetes.exec
      approver =
        Task.async(fn ->
          activity = await_job_activity(job.id)
          assert activity.type == :exec
          assert activity.status == :needs_approval
          assert activity.prompt =~ "cat /etc/hostname"
          assert activity.result.kube_exec.handle == cluster.handle
          assert activity.result.kube_exec.pod == "api-0"

          {:ok, activity} =
            Console.Deployments.Workbenches.update_job_activity(
              %{status: :successful, result: %{output: "api-0"}},
              activity
            )

          Recurse.handle_event(%Console.PubSub.WorkbenchJobActivityUpdated{item: activity})
          {:ok, activity}
        end)

      assert {:ok, result} = Engine.run(engine)
      assert {:ok, activity} = Task.await(approver, :timer.seconds(5))
      assert activity.status == :successful
      assert result.status == :successful
      assert result.result.conclusion == "hostname inspected"
    end
  end

  defp await_job_activity(job_id, attempts \\ 80)
  defp await_job_activity(_, 0), do: flunk("timed out waiting for exec activity")
  defp await_job_activity(job_id, attempts) do
    case Console.Repo.get_by(Console.Schema.WorkbenchJobActivity, workbench_job_id: job_id) do
      %Console.Schema.WorkbenchJobActivity{} = activity -> activity
      nil ->
        Process.sleep(50)
        await_job_activity(job_id, attempts - 1)
    end
  end

  defp wait_for_coding_activity(job_id, attempts \\ 100)
  defp wait_for_coding_activity(_, 0), do: flunk("timed out waiting for coding activity")
  defp wait_for_coding_activity(job_id, attempts) do
    Console.Schema.WorkbenchJobActivity.for_workbench_job(job_id)
    |> Console.Schema.WorkbenchJobActivity.for_type(:coding)
    |> Repo.one()
    |> case do
      %{agent_run_id: id} = activity when is_binary(id) -> activity
      _ ->
        Process.sleep(50)
        wait_for_coding_activity(job_id, attempts - 1)
    end
  end

  defp wait_for_run_subscriber(run_id, attempts \\ 100)
  defp wait_for_run_subscriber(_, 0), do: flunk("timed out waiting for the engine to await the agent run")
  defp wait_for_run_subscriber(run_id, attempts) do
    case :pg.get_members({:wb_agent, run_id}) do
      [_ | _] -> :ok
      [] ->
        Process.sleep(50)
        wait_for_run_subscriber(run_id, attempts - 1)
    end
  end

  defp capture_workbench_spans(fun) do
    {application, version, schema_url} = :opentelemetry.get_application(Engine)
    original_tracer = :opentelemetry.get_application_tracer(Engine)
    provider = :workbench_engine_test_tracer

    {:ok, pid} =
      :otel_tracer_provider_sup.start(
        provider,
        :otel_resource.create([]),
        %{
          id_generator: :otel_id_generator,
          sampler: {:parent_based, %{root: :always_on}},
          processors: [{:otel_simple_processor, %{exporter: {:otel_exporter_pid, self()}}}],
          deny_list: []
        }
    )

    tracer =
      :otel_tracer_provider.get_tracer(provider, application, version, schema_url)
    tracer_key = {:opentelemetry, :global, :tracer, {application, version, schema_url}}

    # The installed OpenTelemetry API exposes only `set_tracer/2`, while
    # application tracers are cached by name, version, and schema URL.
    :persistent_term.put(tracer_key, tracer)

    try do
      {fun.(), receive_spans()}
    after
      :persistent_term.put(tracer_key, original_tracer)
      :ok = :supervisor.terminate_child(:otel_tracer_provider_sup, pid)
    end
  end

  defp receive_spans(spans \\ []) do
    receive do
      {:span, span} -> receive_spans([span | spans])
    after
      100 -> Enum.reverse(spans)
    end
  end
end
