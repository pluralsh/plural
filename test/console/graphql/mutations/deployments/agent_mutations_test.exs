defmodule Console.GraphQL.Mutations.Deployments.AgentMutationsTest do
  use Console.DataCase, async: true
  use Mimic
  alias Console.Schema.AgentRuntime

  describe "upsertAgentRuntime" do
    test "a cluster can upsert an agent runtime" do
      cluster = insert(:cluster, allow_agents: true)
      user = insert(:user)

      {:ok, %{data: %{"upsertAgentRuntime" => runtime}}} = run_query("""
        mutation Upsert($attrs: AgentRuntimeAttributes!) {
          upsertAgentRuntime(attributes: $attrs) {
            id
            name
            type
            createBindings { user { id } }
          }
        }
      """, %{"attrs" => %{
        "name" => "test",
        "type" => "CLAUDE",
        "createBindings" => [%{"userEmail" => user.email}]
      }}, %{cluster: cluster})

      assert runtime["id"]
      assert runtime["name"] == "test"
      assert runtime["type"] == "CLAUDE"
      assert hd(runtime["createBindings"])["user"]["id"] == user.id
    end

    test "a cluster can upsert an agent runtime with an scm connection" do
      cluster = insert(:cluster, allow_agents: true)
      conn = insert(:scm_connection, name: "github")

      {:ok, %{data: %{"upsertAgentRuntime" => runtime}}} = run_query("""
        mutation Upsert($attrs: AgentRuntimeAttributes!) {
          upsertAgentRuntime(attributes: $attrs) {
            id
            name
          }
        }
      """, %{"attrs" => %{
        "name" => "test",
        "type" => "CLAUDE",
        "scmConnection" => conn.name
      }}, %{cluster: cluster})

      assert runtime["name"] == "test"
      assert refetch(%AgentRuntime{id: runtime["id"]}).connection_id == conn.id
    end

    test "an admin can upsert an agent runtime" do
      cluster = insert(:cluster, allow_agents: true)
      admin = insert(:user, roles: %{admin: true})
      user = insert(:user)

      {:ok, %{data: %{"upsertAgentRuntime" => runtime}}} = run_query("""
        mutation Upsert($attrs: AgentRuntimeAttributes!) {
          upsertAgentRuntime(attributes: $attrs) {
            id
            name
            type
            cluster { id }
            createBindings { user { id } }
          }
        }
      """, %{"attrs" => %{
        "name" => "test",
        "type" => "CLAUDE",
        "clusterId" => cluster.id,
        "createBindings" => [%{"userEmail" => user.email}]
      }}, %{current_user: admin})

      assert runtime["id"]
      assert runtime["name"] == "test"
      assert runtime["type"] == "CLAUDE"
      assert runtime["cluster"]["id"] == cluster.id
      assert hd(runtime["createBindings"])["user"]["id"] == user.id
    end

    test "a non-admin user cannot upsert an agent runtime" do
      cluster = insert(:cluster, allow_agents: true)
      user = insert(:user)

      {:ok, %{errors: [error | _]}} = run_query("""
        mutation Upsert($attrs: AgentRuntimeAttributes!) {
          upsertAgentRuntime(attributes: $attrs) {
            id
          }
        }
      """, %{"attrs" => %{
        "name" => "test",
        "type" => "CLAUDE",
        "clusterId" => cluster.id
      }}, %{current_user: user})

      assert error.message =~ "forbidden"
    end

    test "upserting an agent runtime rejects unknown scm connections" do
      cluster = insert(:cluster, allow_agents: true)

      {:ok, %{errors: [error | _]}} = run_query("""
        mutation Upsert($attrs: AgentRuntimeAttributes!) {
          upsertAgentRuntime(attributes: $attrs) {
            id
          }
        }
      """, %{"attrs" => %{
        "name" => "test",
        "type" => "CLAUDE",
        "scmConnection" => "missing"
      }}, %{cluster: cluster})

      assert error.message =~ "could not find scm connection missing"
    end
  end

  describe "deleteAgentRuntime" do
    test "a cluster can delete an agent runtime" do
      cluster = insert(:cluster, allow_agents: true)
      runtime = insert(:agent_runtime, cluster: cluster)

      {:ok, %{data: %{"deleteAgentRuntime" => del}}} = run_query("""
        mutation Delete($id: ID!) {
          deleteAgentRuntime(id: $id) {
            id
          }
        }
      """, %{"id" => runtime.id}, %{cluster: cluster})

      assert del["id"] == runtime.id
      refute refetch(runtime)
    end

    test "cannot delete an agent runtime still referenced by a workbench" do
      cluster = insert(:cluster, allow_agents: true)
      runtime = insert(:agent_runtime, cluster: cluster)
      insert(:workbench, agent_runtime: runtime)

      {:ok, %{errors: [error | _]}} = run_query("""
        mutation Delete($id: ID!) {
          deleteAgentRuntime(id: $id) {
            id
          }
        }
      """, %{"id" => runtime.id}, %{cluster: cluster})

      assert error.message =~ "workbenches"
      assert refetch(runtime)
    end
  end

  describe "createAgentRun" do
    test "a user can create an agent run" do
      user = insert(:user)
      runtime = insert(:agent_runtime, create_bindings: [%{user_id: user.id}])

      {:ok, %{data: %{"createAgentRun" => run}}} = run_query("""
        mutation Create($runtimeId: ID!, $attrs: AgentRunAttributes!) {
          createAgentRun(runtimeId: $runtimeId, attributes: $attrs) {
            id
            prompt
            branch
            runtime { id }
            user { id }
          }
        }
      """, %{
        "attrs" => %{
          "mode" => "WRITE",
          "prompt" => "test",
          "repository" => "https://github.com/pluralsh/console.git",
          "branch" => "release-1.2"
        },
        "runtimeId" => runtime.id,
      }, %{current_user: user})

      assert run["id"]
      assert run["prompt"] == "test"
      assert run["branch"] == "release-1.2"
      assert run["runtime"]["id"] == runtime.id
      assert run["user"]["id"] == user.id
    end
  end

  describe "createAgentRunPrompt" do
    test "a user can add a prompt to their own agent run" do
      user = insert(:user)
      runtime = insert(:agent_runtime, create_bindings: [%{user_id: user.id}])
      run = insert(:agent_run, runtime: runtime, user: user)

      {:ok, %{data: %{"createAgentRunPrompt" => found}}} = run_query("""
        mutation Prompt($id: ID!, $prompt: String!) {
          createAgentRunPrompt(id: $id, prompt: $prompt) {
            id
            prompt
          }
        }
      """, %{"id" => run.id, "prompt" => "please adjust this"}, %{current_user: user})

      assert found["id"]
      refute found["id"] == run.id
      assert found["prompt"] == "please adjust this"
    end
  end

  describe "updateAgentRun" do
    test "a cluster can update an agent run" do
      cluster = insert(:cluster, allow_agents: true)
      runtime = insert(:agent_runtime, cluster: cluster)
      run = insert(:agent_run, runtime: runtime)

      {:ok, %{data: %{"updateAgentRun" => found}}} = run_query("""
        mutation Update($id: ID!, $attrs: AgentRunStatusAttributes!) {
          updateAgentRun(id: $id, attributes: $attrs) {
            id
            status
            headBranch
          }
        }
      """, %{"id" => run.id, "attrs" => %{"status" => "RUNNING"}}, %{cluster: cluster})

      assert found["id"] == run.id
      assert found["status"] == "RUNNING"
    end

    test "a cluster can set the agent run head branch" do
      cluster = insert(:cluster, allow_agents: true)
      runtime = insert(:agent_runtime, cluster: cluster)
      run = insert(:agent_run, runtime: runtime)

      {:ok, %{data: %{"updateAgentRun" => found}}} = run_query("""
        mutation Update($id: ID!, $attrs: AgentRunStatusAttributes!) {
          updateAgentRun(id: $id, attributes: $attrs) {
            id
            status
            headBranch
          }
        }
      """, %{
        "id" => run.id,
        "attrs" => %{"status" => "RUNNING", "headBranch" => "agent/example"}
      }, %{cluster: cluster})

      assert found["id"] == run.id
      assert found["status"] == "RUNNING"
      assert found["headBranch"] == "agent/example"
    end

    test "a cluster can set agent run usage" do
      cluster = insert(:cluster, allow_agents: true)
      runtime = insert(:agent_runtime, cluster: cluster)
      run = insert(:agent_run, runtime: runtime)

      {:ok, %{data: %{"updateAgentRun" => found}}} = run_query("""
        mutation Update($id: ID!, $attrs: AgentRunStatusAttributes!) {
          updateAgentRun(id: $id, attributes: $attrs) {
            id
            usage {
              inputTokens
              outputTokens
              totalTokens
              cachedTokens
              reasoningTokens
              inputCost
              outputCost
              totalCost
            }
          }
        }
      """, %{
        "id" => run.id,
        "attrs" => %{
          "status" => "RUNNING",
          "usage" => %{
            "inputTokens" => 10,
            "outputTokens" => 5,
            "totalTokens" => 15,
            "cachedTokens" => 3,
            "reasoningTokens" => 2,
            "inputCost" => 0.1,
            "outputCost" => 0.2,
            "totalCost" => 0.3
          }
        }
      }, %{cluster: cluster})

      assert found["id"] == run.id
      assert found["usage"]["inputTokens"] == 10
      assert found["usage"]["outputTokens"] == 5
      assert found["usage"]["totalTokens"] == 15
      assert found["usage"]["cachedTokens"] == 3
      assert found["usage"]["reasoningTokens"] == 2
      assert found["usage"]["inputCost"] == 0.1
      assert found["usage"]["outputCost"] == 0.2
      assert found["usage"]["totalCost"] == 0.3
      assert refetch(run).usage.total_tokens == 15
    end
  end

  describe "cancelAgentRun" do
    test "a user can cancel their own agent run" do
      user = insert(:user)
      runtime = insert(:agent_runtime, create_bindings: [%{user_id: user.id}])
      run = insert(:agent_run, runtime: runtime, user: user)

      {:ok, %{data: %{"cancelAgentRun" => found}}} = run_query("""
        mutation Cancel($id: ID!) {
          cancelAgentRun(id: $id) {
            id
            status
          }
        }
      """, %{"id" => run.id}, %{current_user: user})

      assert found["id"] == run.id
      assert found["status"] == "CANCELLED"
    end
  end

  describe "approveAgentRun" do
    test "a user can approve their own pending approval agent run" do
      user = insert(:user)
      runtime = insert(:agent_runtime, create_bindings: [%{user_id: user.id}])
      run = insert(:agent_run,
        runtime: runtime,
        user: user,
        approval: true,
        status: :pending_approval
      )

      {:ok, %{data: %{"approveAgentRun" => found}}} = run_query("""
        mutation Approve($id: ID!) {
          approveAgentRun(id: $id) {
            id
            approvedAt
          }
        }
      """, %{"id" => run.id}, %{current_user: user})

      assert found["id"] == run.id
      assert found["approvedAt"]
    end

    test "a user cannot approve another user's agent run" do
      user = insert(:user)
      runtime = insert(:agent_runtime, create_bindings: [%{user_id: user.id}])
      run = insert(:agent_run,
        runtime: runtime,
        user: insert(:user),
        approval: true,
        status: :pending_approval
      )

      {:ok, %{errors: [_ | _]}} = run_query("""
        mutation Approve($id: ID!) {
          approveAgentRun(id: $id) {
            id
          }
        }
      """, %{"id" => run.id}, %{current_user: user})
    end
  end

  describe "agentPullRequest" do
    test "a user can create a pull request" do
      user    = insert(:user)
      runtime = insert(:agent_runtime, create_bindings: [%{user_id: user.id}])
      run     = insert(:agent_run,
        runtime: runtime,
        flow: insert(:flow),
        user: user,
        repository: "https://github.com/pluralsh/console.git"
      )
      insert(:scm_connection, default: true)

      expect(Console.Deployments.Pr.Dispatcher, :pr, fn _, "a pr", "a body", "https://github.com/pluralsh/console.git", "main", "plrl/ai/pr-test" ->
        {:ok, %{url: "https://github.com/pr/url", title: "a pr"}}
      end)

      {:ok, %{data: %{"agentPullRequest" => pr}}} = run_query("""
        mutation AgentPullRequest($runId: ID!, $attrs: AgentPullRequestAttributes!) {
          agentPullRequest(runId: $runId, attributes: $attrs) {
            id
            title
            difficulty {
              type
              lines
            }
          }
        }
      """, %{
        "runId" => run.id,
        "attrs" => %{
          "title" => "a pr",
          "body" => "a body",
          "base" => "main",
          "head" => "plrl/ai/pr-test",
          "difficulty" => %{"type" => "GITOPS", "lines" => 42}
        }
      }, %{current_user: user})

      assert pr["id"]
      assert pr["title"] == "a pr"
      assert pr["difficulty"] == %{"type" => "GITOPS", "lines" => 42}
    end
  end

  describe "agentPrReview" do
    test "converts the review input to typed structs" do
      insert(:scm_connection, default: true)
      user = insert(:user)
      run = insert(:agent_run, user: user, mode: :review)
      pr = insert(:pull_request, url: "https://github.com/pluralsh/console/pull/42")

      expect(Console.Deployments.Pr.Dispatcher, :agent_review, fn _, found, review ->
        assert found.id == pr.id
        assert %Console.Deployments.Pr.Review{} = review
        assert [%Console.Deployments.Pr.Review.FileSummary{filename: "lib/example.ex"}] =
                 review.files

        assert [
                 %Console.Deployments.Pr.Review.Comment{
                   priority: :p1,
                   line: 12,
                   title: "Unhandled error"
                 }
               ] =
                 review.comments

        {:ok, "review-42"}
      end)

      assert {:ok, %{data: %{"agentPrReview" => result}}} =
               run_query(
                 """
                 mutation AgentPrReview($runId: ID!, $attrs: AgentPrReviewAttributes!) {
                   agentPrReview(runId: $runId, attributes: $attrs) {
                     id
                     title
                   }
                 }
                 """,
                 %{
                   "runId" => run.id,
                   "attrs" => %{
                     "url" => pr.url,
                     "confidence" => "B",
                     "summary" => "Safe refactor",
                     "confidenceComment" => "The behavior is covered by tests.",
                     "files" => [
                       %{"filename" => "lib/example.ex", "summary" => "Extracts a helper."}
                     ],
                     "comments" => [
                       %{
                         "filename" => "lib/example.ex",
                         "line" => 12,
                         "title" => "Unhandled error",
                         "body" => "Handle this error.",
                         "priority" => "P1"
                       }
                     ]
                   }
                 },
                 %{current_user: user}
               )

      assert result["id"] == pr.id
      assert refetch(pr).review_comment_id == "review-42"
    end
  end

  describe "updateAgentRunAnalysis" do
    test "a user can update an agent run analysis" do
      user = insert(:user)
      runtime = insert(:agent_runtime, create_bindings: [%{user_id: user.id}])
      run = insert(:agent_run, runtime: runtime, user: user)

      {:ok, %{data: %{"updateAgentRunAnalysis" => found}}} = run_query("""
        mutation Update($id: ID!, $attrs: AgentAnalysisAttributes!) {
          updateAgentRunAnalysis(id: $id, attributes: $attrs) {
            id
            analysis {
              summary
              analysis
              bullets
            }
          }
        }
      """, %{
        "id" => run.id,
        "attrs" => %{"analysis" => "a analysis", "summary" => "a summary", "bullets" => ["a bullet"]}
      }, %{current_user: user})

      assert found["id"] == run.id
      assert found["analysis"]["analysis"] == "a analysis"
      assert found["analysis"]["summary"] == "a summary"
      assert found["analysis"]["bullets"] == ["a bullet"]
    end
  end

  describe "updateAgentRunTodos" do
    test "a user can update an agent run todos" do
      user = insert(:user)
      runtime = insert(:agent_runtime, create_bindings: [%{user_id: user.id}])
      run = insert(:agent_run, runtime: runtime, user: user)

      {:ok, %{data: %{"updateAgentRunTodos" => found}}} = run_query("""
        mutation Update($id: ID!, $todos: [AgentTodoAttributes!]) {
          updateAgentRunTodos(id: $id, todos: $todos) {
            id
            todos {
              title
              description
              done
            }
          }
        }
      """, %{
        "id" => run.id,
        "todos" => [
          %{"title" => "a todo", "description" => "a description", "done" => true}
        ]
      }, %{current_user: user})

      assert found["id"] == run.id
      assert hd(found["todos"])["title"] == "a todo"
      assert hd(found["todos"])["description"] == "a description"
      assert hd(found["todos"])["done"]
    end
  end

  describe "shareAgentRun" do
    test "a user can share their own agent run" do
      user = insert(:user)
      run = insert(:agent_run, user: user)

      {:ok, %{data: %{"shareAgentRun" => shared}}} = run_query("""
        mutation Share($id: ID!, $shared: Boolean!) {
          shareAgentRun(id: $id, shared: $shared) {
            id
            shared
          }
        }
      """, %{"id" => run.id, "shared" => true}, %{current_user: user})

      assert shared["id"] == run.id
      assert shared["shared"]
    end

    test "a user can unshare their own agent run" do
      user = insert(:user)
      run = insert(:agent_run, user: user, shared: true)

      {:ok, %{data: %{"shareAgentRun" => unshared}}} = run_query("""
        mutation Share($id: ID!, $shared: Boolean!) {
          shareAgentRun(id: $id, shared: $shared) {
            id
            shared
          }
        }
      """, %{"id" => run.id, "shared" => false}, %{current_user: user})

      assert unshared["id"] == run.id
      refute unshared["shared"]
    end
  end

  describe "createAgentRunUpload" do
    test "a cluster can create an agent run upload" do
      cluster = insert(:cluster, allow_agents: true)
      runtime = insert(:agent_runtime, cluster: cluster)
      run = insert(:agent_run, runtime: runtime)

      stub(Console, :conf, fn :object_store -> true end)

      {:ok, %{data: %{"createAgentRunUpload" => upload}}} = run_query("""
        mutation Create($runId: ID!, $attrs: AgentRunUploadAttributes!) {
          createAgentRunUpload(runId: $runId, attributes: $attrs) {
            id
            agentRun { id }
          }
        }
      """, %{
        "runId" => run.id,
        "attrs" => %{}
      }, %{cluster: cluster})

      assert upload["id"]
      assert upload["agentRun"]["id"] == run.id
    end
  end

  describe "createAgentMessage" do
    test "a user can create an agent message" do
      runtime = insert(:agent_runtime)
      run = insert(:agent_run, runtime: runtime)

      {:ok, %{data: %{"createAgentMessage" => message}}} = run_query("""
        mutation Create($runId: ID!, $attrs: AgentMessageAttributes!) {
          createAgentMessage(runId: $runId, attributes: $attrs) {
            id
            message
            role
          }
        }
      """, %{
        "runId" => run.id,
        "attrs" => %{"message" => "a message", "role" => "USER"}
      }, %{cluster: runtime.cluster})

      assert message["id"]
      assert message["message"] == "a message"
      assert message["role"] == "USER"
    end
  end

  describe "agentMessageOutput" do
    test "a cluster can publish command output for an agent message" do
      runtime = insert(:agent_runtime)
      run = insert(:agent_run, runtime: runtime)
      message = insert(:agent_message, agent_run: run)

      {:ok, %{data: %{"agentMessageOutput" => output}}} = run_query("""
        mutation Output($attrs: AgentMessageOutputAttributes!) {
          agentMessageOutput(attributes: $attrs) {
            messageId
            agentRunId
            stdout
            stderr
          }
        }
      """, %{
        "attrs" => %{
          "messageId" => message.id,
          "stdout" => "command output",
          "stderr" => "command error"
        }
      }, %{cluster: runtime.cluster})

      assert output == %{
        "messageId" => message.id,
        "agentRunId" => run.id,
        "stdout" => "command output",
        "stderr" => "command error"
      }
    end

    test "a user cannot publish command output" do
      runtime = insert(:agent_runtime)
      run = insert(:agent_run, runtime: runtime)
      message = insert(:agent_message, agent_run: run)

      {:ok, %{errors: [error | _]}} = run_query("""
        mutation Output($attrs: AgentMessageOutputAttributes!) {
          agentMessageOutput(attributes: $attrs) {
            messageId
          }
        }
      """, %{
        "attrs" => %{"messageId" => message.id}
      }, %{current_user: insert(:user)})

      assert error.message == "unauthenticated"
    end
  end

  describe "updateAgentMessage" do
    test "a cluster can update an agent message" do
      runtime = insert(:agent_runtime)
      run = insert(:agent_run, runtime: runtime)
      message = insert(:agent_message, agent_run: run)

      {:ok, %{data: %{"updateAgentMessage" => updated}}} = run_query("""
        mutation Update($id: ID!, $attrs: AgentMessageAttributes!) {
          updateAgentMessage(id: $id, attributes: $attrs) {
            id
            metadata { completedAt tool { name state output } }
          }
        }
      """, %{
        "id" => message.id,
        "attrs" => %{
          "message" => message.message,
          "role" => "USER",
          "metadata" => %{
            "completedAt" => "2026-08-04T20:00:00.000000Z",
            "tool" => %{"name" => "shell", "state" => "COMPLETED", "output" => "0 failures"}
          }
        }
      }, %{cluster: runtime.cluster})

      assert updated["id"] == message.id
      assert updated["metadata"]["completedAt"] == "2026-08-04T20:00:00.000000Z"
      assert updated["metadata"]["tool"] == %{"name" => "shell", "state" => "COMPLETED", "output" => "0 failures"}
    end
  end
end
