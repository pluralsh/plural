defmodule Console.GraphQL.Queries.Deployments.AgentQueriesTest do
  use Console.DataCase, async: true
  alias Console.Deployments.Workbenches
  alias Console.Schema.ScmConnection

  describe "agentRuntimes" do
    test "it can list runtimes a user can access" do
      user = insert(:user)
      runtimes = insert_list(3, :agent_runtime, create_bindings: [%{user_id: user.id}])
      insert_list(3, :agent_runtime)

      {:ok, %{data: %{"agentRuntimes" => found}}} = run_query("""
        query {
          agentRuntimes(first: 5) {
            edges { node { id } }
          }
        }
      """, %{}, %{current_user: Console.Services.Rbac.preload(user)})

      assert from_connection(found)
             |> ids_equal(runtimes)
    end
  end

  describe "agentRuns" do
    test "it can list a users runs" do
      user = insert(:user)
      runs = insert_list(3, :agent_run, user: user)
      insert_list(3, :agent_run)

      {:ok, %{data: %{"agentRuns" => found}}} = run_query("""
        query {
          agentRuns(first: 5) { edges { node { id } } }
        }
      """, %{}, %{current_user: user})

      assert from_connection(found)
             |> ids_equal(runs)
    end

    test "it can filter runs by status" do
      user = insert(:user)
      pending_approval = insert_list(2, :agent_run, user: user, status: :pending_approval)
      insert_list(2, :agent_run, user: user, status: :running)
      insert_list(2, :agent_run, status: :pending_approval)

      {:ok, %{data: %{"agentRuns" => found}}} = run_query("""
        query AgentRuns($status: AgentRunStatus!) {
          agentRuns(first: 10, status: $status) {
            edges { node { id status } }
          }
        }
      """, %{"status" => "PENDING_APPROVAL"}, %{current_user: user})

      nodes = from_connection(found)
      assert length(nodes) == 2
      assert Enum.all?(nodes, &(&1["status"] == "PENDING_APPROVAL"))
      assert ids_equal(nodes, pending_approval)
    end
  end

  describe "agentRun" do
    test "a shared devbox run exposes the thread destination only to readers of the workbench" do
      reader = insert(:user)
      wb = insert(:workbench, read_bindings: [%{user_id: reader.id}])
      instance = insert(:devbox_instance, workbench: wb)
      thread = insert(:devbox_instance_session, instance: instance)
      run = insert_devbox_run( shared: true, runner_type: :devbox, devbox_instance_id: instance.id, devbox_instance_session_id: thread.id)
      query = """
        query Shared($id: ID!) {
          sharedAgentRun(id: $id) { id runnerType devboxInstanceId devboxInstanceSessionId devboxWorkbenchId }
        }
      """
      assert {:ok, %{data: %{"sharedAgentRun" => visible}}} = run_query(query, %{"id" => run.id}, %{current_user: reader})
      assert visible["devboxWorkbenchId"] == wb.id
      assert visible["devboxInstanceId"] == instance.id
      assert visible["devboxInstanceSessionId"] == thread.id
      assert {:ok, %{data: %{"sharedAgentRun" => summary}}} = run_query(query, %{"id" => run.id}, %{current_user: insert(:user)})
      assert summary == %{"id" => run.id, "runnerType" => "DEVBOX", "devboxWorkbenchId" => nil, "devboxInstanceId" => nil, "devboxInstanceSessionId" => nil}

      threads = "query Threads($id: ID!) { devboxInstance(id: $id) { threads { agentRunId } } }"
      assert {:ok, %{data: %{"devboxInstance" => %{"threads" => [%{"agentRunId" => link}]}}}} =
        run_query(threads, %{"id" => instance.id}, %{current_user: reader})
      assert link == run.id
      {:ok, _} = Console.Deployments.Agents.share_agent_run(run.id, false, run.user)
      assert {:ok, %{data: %{"devboxInstance" => %{"threads" => [%{"agentRunId" => nil}]}}}} =
        run_query(threads, %{"id" => instance.id}, %{current_user: reader})
    end

    test "shared run PRs expose their summary while devbox attribution follows workbench access" do
      reader = insert(:user)
      wb = insert(:workbench, read_bindings: [%{user_id: reader.id}])
      instance = insert(:devbox_instance, workbench: wb)
      thread = insert(:devbox_instance_session, instance: instance)
      run = insert_devbox_run( shared: true, runner_type: :devbox, devbox_instance_id: instance.id, devbox_instance_session_id: thread.id)
      pr = insert(:pull_request, source: :mcp, agent_run: run, workbench: wb, devbox: instance.devbox,
                  devbox_instance: instance, devbox_instance_session: thread, metadata: %{"position" => 1})
      query = """
        query Shared($id: ID!) {
          sharedAgentRun(id: $id) {
            repository workbenchMcpUrl
            pullRequests { __typename url metadata devbox { id } devboxThread { id } devboxInstance { id } }
          }
        }
      """
      assert {:ok, %{data: %{"sharedAgentRun" => %{"repository" => repo, "pullRequests" => [public]}}}} =
        run_query(query, %{"id" => run.id}, %{current_user: insert(:user)})
      assert repo == run.repository
      assert public == %{"__typename" => "PullRequest", "url" => pr.url, "metadata" => nil, "devbox" => nil, "devboxThread" => nil, "devboxInstance" => nil}
      assert {:ok, %{data: %{"sharedAgentRun" => %{"pullRequests" => [private]}}}} =
        run_query(query, %{"id" => run.id}, %{current_user: reader})
      assert private == %{"__typename" => "PullRequest", "url" => pr.url, "metadata" => pr.metadata, "devbox" => %{"id" => instance.devbox_id},
                          "devboxThread" => %{"id" => thread.id}, "devboxInstance" => %{"id" => instance.id}}
    end

    test "devbox run usage follows its bound thread without charging it to the job again" do
      wb = insert(:workbench, budget: %Console.Schema.Workbench.Budget{
        enabled: true, maximum: 1000, min_free: 1, unit: :token, last: 1000, last_updated: DateTime.utc_now()
      })
      instance = insert(:devbox_instance, workbench: wb)
      thread = insert(:devbox_instance_session, instance: instance)
      run = insert_devbox_run( runner_type: :devbox, devbox_instance_id: instance.id, devbox_instance_session_id: thread.id)
      report = %{instance_id: instance.id, sessions: [
        %{thread_id: thread.id, revision: 1, usage: %{total_tokens: 80, input_tokens: 60, cost: %{amount: 0.02}}}
      ]}
      assert {:ok, %{sessions_applied: 1}} = Console.Devboxes.Ingest.upsert_instance_index(report, instance.devbox.cluster)
      assert {:ok, %{sessions_applied: 0}} = Console.Devboxes.Ingest.upsert_instance_index(report, instance.devbox.cluster)

      assert {:ok, %{data: %{"agentRun" => %{"usage" => usage}}}} = run_query("""
        query AgentRun($id: ID!) { agentRun(id: $id) { usage { totalTokens inputTokens totalCost inputCost } } }
      """, %{"id" => run.id}, %{current_user: run.user})
      assert usage == %{"totalTokens" => 80, "inputTokens" => 60, "totalCost" => 0.02, "inputCost" => nil}
      assert refetch(wb).budget.last == 920
      refute refetch(run).usage
    end

    test "a user can fetch a run they can read" do
      user = insert(:user)
      run = insert(:agent_run, user: user)
      ignore = insert(:agent_run)

      {:ok, %{data: %{"agentRun" => found}}} = run_query("""
        query AgentRun($id: ID!) {
          agentRun(id: $id) { id }
        }
      """, %{"id" => run.id}, %{current_user: user})

      assert found["id"] == run.id

      {:ok, %{errors: [_ | _]}} = run_query("""
        query AgentRun($id: ID!) {
          agentRun(id: $id) { id }
        }
      """, %{"id" => ignore.id}, %{current_user: user})
    end

    test "a cluster can fetch a run they are the runner cluster for" do
      cluster = insert(:cluster, allow_agents: true)
      runtime = insert(:agent_runtime, cluster: cluster)
      run = insert(:agent_run, runtime: runtime)
      conn = insert(:scm_connection,
        default: true,
        proxy: %ScmConnection.Proxy{url: "http://proxy.example.com:8080", noproxy: "github.internal"}
      )

      {:ok, %{data: %{"agentRun" => found}}} = run_query("""
        query AgentRun($id: ID!) {
          agentRun(id: $id) {
            id
            scmCreds {
              username
              token
              expiresAt
              proxy {
                enabled
                url
                noproxy
              }
            }
            pluralCreds {
              token
              url
            }
          }
        }
      """, %{"id" => run.id}, %{cluster: cluster})

      assert found["id"] == run.id
      assert found["scmCreds"]["username"] == "apikey"
      assert found["scmCreds"]["token"] == conn.token
      refute found["scmCreds"]["expiresAt"]
      assert found["scmCreds"]["proxy"] == %{
        "enabled" => true,
        "url" => "http://proxy.example.com:8080",
        "noproxy" => "github.internal"
      }
      assert found["pluralCreds"]["token"]
      assert found["pluralCreds"]["url"]
    end

    test "only the cluster executing an agent run can fetch its plural creds" do
      user = insert(:user)
      run = insert(:agent_run, runtime: insert(:agent_runtime, cluster: insert(:cluster)), user: user)
      query = "query AgentRun($id: ID!) { agentRun(id: $id) { id pluralCreds { token } } }"

      for ctx <- [%{current_user: user}, %{current_user: admin_user()}, %{cluster: insert(:cluster)}] do
        {:ok, %{errors: [_ | _]} = res} = run_query(query, %{"id" => run.id}, ctx)
        refute get_in(res, [:data, "agentRun", "pluralCreds"])
      end
    end

    test "clusters only get download urls for attachments of agent runs they run" do
      cluster = insert(:cluster, allow_agents: true)
      run = insert(:agent_run, runtime: insert(:agent_runtime, cluster: cluster))
      prompt = Console.Repo.insert!(%Console.Schema.AgentPrompt{agent_run_id: run.id, prompt: "more", seq: 1})
      other = insert(:agent_run, runtime: insert(:agent_runtime, cluster: insert(:cluster)))
      insert(:attachment, agent_run: other, agent_prompt: prompt)

      {:ok, %{data: %{"agentRun" => found}}} = run_query("""
        query AgentRun($id: ID!) {
          agentRun(id: $id) { prompts { attachments { id downloadUrl } } }
        }
      """, %{"id" => run.id}, %{cluster: cluster})

      assert [%{"attachments" => [%{"id" => _, "downloadUrl" => nil}]}] = found["prompts"]
    end

    test "a cluster can't read the attachments of an agent run it doesn't run" do
      run = insert(:agent_run, runtime: insert(:agent_runtime, cluster: insert(:cluster)))
      insert(:attachment, agent_run: run)

      {:ok, %{errors: [_ | _]}} = run_query("""
        query AgentRun($id: ID!) {
          agentRun(id: $id) { attachments { downloadUrl } }
        }
      """, %{"id" => run.id}, %{cluster: insert(:cluster)})
    end

    test "a runner cluster can download run and prompt attachments as the run's user" do
      cluster = insert(:cluster, allow_agents: true)
      user = insert(:user)
      runtime = insert(:agent_runtime, cluster: cluster)
      run = insert(:agent_run, runtime: runtime, user: user)
      prompt = Console.Repo.insert!(%Console.Schema.AgentPrompt{agent_run_id: run.id, prompt: "more", seq: 1})
      workbench = insert(:workbench)
      att = insert(:attachment, workbench: workbench, agent_run: run, path: "/reports/a.md", filename: "a.md")
      patt = insert(:attachment, workbench: workbench, agent_run: run, agent_prompt: prompt)

      {:ok, %{data: %{"agentRun" => found}}} = run_query("""
        query AgentRun($id: ID!) {
          agentRun(id: $id) {
            attachments { id filename path downloadUrl }
            prompts { attachments { id downloadUrl } }
          }
        }
      """, %{"id" => run.id}, %{cluster: cluster})

      assert [%{"id" => id, "filename" => "a.md", "downloadUrl" => url}] = found["attachments"]
      assert id == att.id
      %{query: query} = URI.parse(url)
      {:ok, {wid, "/reports/a.md", uid}} = Console.Deployments.WorkbenchFiles.verify_download_token(URI.decode_query(query)["token"])
      assert wid == workbench.id
      assert uid == user.id

      assert [%{"attachments" => [%{"id" => pid, "downloadUrl" => purl}]}] = found["prompts"]
      assert pid == patt.id
      assert purl
    end

    test "a cluster receives scm creds from the runtime's bound connection" do
      cluster = insert(:cluster, allow_agents: true)
      insert(:scm_connection, default: true, token: "default-token")
      runtime_conn = insert(:scm_connection, name: "runtime-github", token: "runtime-token")
      runtime = insert(:agent_runtime, cluster: cluster, connection: runtime_conn)
      run = insert(:agent_run, runtime: runtime)

      {:ok, %{data: %{"agentRun" => found}}} = run_query("""
        query AgentRun($id: ID!) {
          agentRun(id: $id) {
            id
            scmCreds {
              token
            }
          }
        }
      """, %{"id" => run.id}, %{cluster: cluster})

      assert found["scmCreds"]["token"] == "runtime-token"
    end

    test "a cluster cannot fetch a run if its not the runner cluster" do
      cluster = insert(:cluster, allow_agents: true)
      run = insert(:agent_run)

      {:ok, %{errors: [_ | _]}} = run_query("""
        query AgentRun($id: ID!) {
          agentRun(id: $id) { id }
        }
      """, %{"id" => run.id}, %{cluster: cluster})
    end

    test "it exposes the workbench job when the run is linked to a workbench activity" do
      user = insert(:user)
      workbench = insert(:workbench, name: "infra-debugger")
      job = insert(:workbench_job, workbench: workbench)
      activity = insert(:workbench_job_activity, workbench_job: job, type: :coding)
      run = insert(:agent_run, user: user)

      {:ok, _} = Workbenches.associate_agent_run(activity, run.id)

      {:ok, %{data: %{"agentRun" => found}}} = run_query("""
        query AgentRun($id: ID!) {
          agentRun(id: $id) {
            id
            workbenchMcpUrl
            workbenchJob {
              id
              workbench { id name }
            }
          }
        }
      """, %{"id" => run.id}, %{current_user: user})

      assert found["id"] == run.id
      assert found["workbenchJob"]["id"] == job.id
      assert found["workbenchJob"]["workbench"]["id"] == workbench.id
      assert found["workbenchJob"]["workbench"]["name"] == "infra-debugger"
      assert found["workbenchMcpUrl"] == Console.Deployments.Services.api_url("mcp/workbench/agent-runs/#{run.id}")
    end

    test "it returns null workbenchJob when the run is not linked to a workbench activity" do
      user = insert(:user)
      run = insert(:agent_run, user: user)

      {:ok, %{data: %{"agentRun" => found}}} = run_query("""
        query AgentRun($id: ID!) {
          agentRun(id: $id) {
            id
            workbenchMcpUrl
            workbenchJob { id }
          }
        }
      """, %{"id" => run.id}, %{current_user: user})

      assert found["id"] == run.id
      refute found["workbenchJob"]
      refute found["workbenchMcpUrl"]
    end
  end

  describe "agentRuntime" do
    test "a user can fetch a runtime they can create runs on" do
      user = insert(:user)
      runtime = insert(:agent_runtime, create_bindings: [%{user_id: user.id}])
      insert(:agent_runtime)

      {:ok, %{data: %{"agentRuntime" => found}}} = run_query("""
        query AgentRuntime($id: ID!) {
          agentRuntime(id: $id) { id }
        }
      """, %{"id" => runtime.id}, %{current_user: Console.Services.Rbac.preload(user)})

      assert found["id"] == runtime.id
    end

    test "a user cannot fetch a runtime they cannot create runs on" do
      user = insert(:user)
      runtime = insert(:agent_runtime)
      insert(:agent_runtime, create_bindings: [%{user_id: user.id}])

      {:ok, %{errors: [_ | _]}} = run_query("""
        query AgentRuntime($id: ID!) {
          agentRuntime(id: $id) { id }
        }
      """, %{"id" => runtime.id}, %{current_user: insert(:user)})
    end

    test "a user can fetch a runtime by name and cluster id" do
      user    = insert(:user)
      cluster = insert(:cluster, allow_agents: true)
      runtime = insert(:agent_runtime, cluster: cluster, create_bindings: [%{user_id: user.id}])

      {:ok, %{data: %{"agentRuntime" => found}}} = run_query("""
        query AgentRuntime($name: String!, $clusterId: ID!) {
          agentRuntime(name: $name, clusterId: $clusterId) { id }
        }
      """, %{"name" => runtime.name, "clusterId" => cluster.id}, %{current_user: user})

      assert found["id"] == runtime.id
    end

    test "a cluster can fetch their own runtime" do
      cluster = insert(:cluster, allow_agents: true)
      runtime = insert(:agent_runtime, cluster: cluster)
      ignore = insert(:agent_runtime)

      {:ok, %{data: %{"agentRuntime" => found}}} = run_query("""
        query AgentRuntime($id: ID!) {
          agentRuntime(id: $id) { id }
        }
      """, %{"id" => runtime.id}, %{cluster: cluster})

      assert found["id"] == runtime.id

      {:ok, %{errors: [_ | _]}} = run_query("""
        query AgentRuntime($id: ID!) {
          agentRuntime(id: $id) { id }
        }
      """, %{"id" => ignore.id}, %{cluster: cluster})
    end

    test "a cluster sideload pending runs" do
      cluster = insert(:cluster, allow_agents: true)
      runtime = insert(:agent_runtime, cluster: cluster)
      runs = insert_list(3, :agent_run, runtime: runtime, status: :pending)
      insert_list(3, :agent_run, runtime: runtime, status: :running)

      {:ok, %{data: %{"agentRuntime" => found}}} = run_query("""
        query AgentRuntime($id: ID!) {
          agentRuntime(id: $id) {
            pendingRuns(first: 5) { edges { node { id } } }
          }
        }
      """, %{"id" => runtime.id}, %{cluster: cluster})

      assert from_connection(found["pendingRuns"])
             |> ids_equal(runs)
    end
  end

  describe "sharedAgentRun" do
    test "a user can fetch a shared agent run" do
      run = insert(:agent_run, shared: true)

      {:ok, %{data: %{"sharedAgentRun" => found}}} = run_query("""
        query SharedAgentRun($id: ID!) {
          sharedAgentRun(id: $id) {
            id
            shared
          }
        }
      """, %{"id" => run.id}, %{current_user: insert(:user)})

      assert found["id"] == run.id
      assert found["shared"]
    end

    test "a random user cannot fetch a non-shared agent run" do
      user = insert(:user)
      run = insert(:agent_run)

      {:ok, %{errors: [_ | _]}} = run_query("""
        query SharedAgentRun($id: ID!) {
          sharedAgentRun(id: $id) { id }
        }
      """, %{"id" => run.id}, %{current_user: user})
    end
  end

  describe "agentRunRepositories" do
    test "a user can list their repositories" do
      user = insert(:user)
      repos = insert_list(3, :agent_run_repository)

      {:ok, %{data: %{"agentRunRepositories" => found}}} = run_query("""
        query AgentRunRepositories {
          agentRunRepositories(first: 5) { edges { node { id } } }
        }
      """, %{}, %{current_user: user})

      assert from_connection(found)
             |> ids_equal(repos)
    end
  end
end
