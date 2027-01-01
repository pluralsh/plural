defmodule Console.Deployments.AgentsTest do
  use Console.DataCase, async: true
  alias Console.Deployments.Agents
  alias Console.Deployments.Pr.Review
  alias Console.PubSub
  alias Console.Schema.{AgentMessage, AgentPrompt, AgentPromptHistory, ScmConnection, WorkbenchJobActivity, WorkbenchJobActivityAgentRun}
  use Mimic

  describe "upsert_agent_runtime/3" do
    test "it can create a new agent run" do
      cluster = insert(:cluster, allow_agents: true)
      user    = insert(:user)
      group   = insert(:group)

      {:ok, runtime} = Agents.upsert_agent_runtime(%{
        name: "test",
        type: :claude,
        create_bindings: [
          %{user_email: user.email},
          %{group_name: group.name}
        ]
      }, cluster)

      assert runtime.name == "test"
      assert length(runtime.create_bindings) == 2
      assert Enum.any?(runtime.create_bindings, & &1.user_id == user.id)
      assert Enum.any?(runtime.create_bindings, & &1.group_id == group.id)
    end

    test "it can handle existing agent runtimes" do
      cluster = insert(:cluster, allow_agents: true)
      user = insert(:user)
      group = insert(:group)
      runtime = insert(:agent_runtime,
        cluster: cluster,
        create_bindings: [%{user_id: user.id}]
      )

      {:ok, updated} = Agents.upsert_agent_runtime(%{
        name: runtime.name,
        create_bindings: [
          %{user_email: user.email},
          %{group_name: group.name}
        ]
      }, cluster)

      assert updated.id == runtime.id
      assert updated.name == runtime.name
      assert length(updated.create_bindings) == 2
      assert Enum.any?(updated.create_bindings, & &1.user_id == user.id)
      assert Enum.any?(updated.create_bindings, & &1.group_id == group.id)
    end

    test "it cannot create multiple default runtimes" do
      cluster = insert(:cluster)
      insert(:agent_runtime, cluster: cluster, default: true)

      {:error, _} = Agents.upsert_agent_runtime(%{
        name: "test",
        default: true
      }, cluster)
    end

    test "it resolves an scm connection name to a connection id" do
      cluster = insert(:cluster, allow_agents: true)
      conn = insert(:scm_connection, name: "github")

      {:ok, runtime} = Agents.upsert_agent_runtime(%{
        name: "test",
        type: :claude,
        scm_connection: conn.name
      }, cluster)

      assert runtime.connection_id == conn.id
    end

    test "it keeps additional scm connections in the order given, and replaces them on update" do
      cluster = insert(:cluster, allow_agents: true)
      gitlab = insert(:scm_connection, name: "gitlab", type: :gitlab)
      ghe = insert(:scm_connection, name: "ghe", base_url: "https://ghe.example.com")

      {:ok, runtime} = Agents.upsert_agent_runtime(%{
        name: "test",
        type: :claude,
        additional_scm_connections: ["ghe", "gitlab", "ghe"]
      }, cluster)

      assert Enum.map(runtime.scm_connections, &{&1.connection_id, &1.position}) == [{ghe.id, 0}, {gitlab.id, 1}]

      {:ok, runtime} = Agents.upsert_agent_runtime(%{name: "test", additional_scm_connections: ["gitlab"]}, cluster)
      assert Enum.map(runtime.scm_connections, & &1.connection_id) == [gitlab.id]

      # the spec is the whole list: leaving the field out clears them
      {:ok, runtime} = Agents.upsert_agent_runtime(%{name: "test"}, cluster)
      assert runtime.scm_connections == []
      refute Console.Repo.exists?(Console.Schema.AgentRuntimeScmConnection)
    end

    test "it rejects unknown additional scm connection names" do
      cluster = insert(:cluster, allow_agents: true)
      insert(:scm_connection, name: "gitlab", type: :gitlab)

      {:error, msg} = Agents.upsert_agent_runtime(%{
        name: "test",
        type: :claude,
        additional_scm_connections: ["gitlab", "missing"]
      }, cluster)

      assert msg == "could not find scm connection missing"
    end

    test "it rejects unknown scm connection names" do
      cluster = insert(:cluster, allow_agents: true)

      {:error, msg} = Agents.upsert_agent_runtime(%{
        name: "test",
        type: :claude,
        scm_connection: "missing"
      }, cluster)

      assert msg == "could not find scm connection missing"
    end

    test "clusters not configured for agents cannot create or update runtimes" do
      cluster = insert(:cluster)
      runtime = insert(:agent_runtime, cluster: cluster)

      {:error, msg} = Agents.upsert_agent_runtime(%{name: "test", type: :claude}, cluster)
      assert msg == "this cluster has not been configured to support agent workloads"

      {:error, ^msg} = Agents.upsert_agent_runtime(%{name: runtime.name}, cluster)
    end

    test "a project can allow agents for all its clusters" do
      cluster = insert(:cluster, project: insert(:project, allow_agents: true))

      {:ok, _} = Agents.upsert_agent_runtime(%{name: "test", type: :claude}, cluster)
    end

    test "the management cluster allows agents by default" do
      cluster = insert(:cluster, self: true)

      {:ok, _} = Agents.upsert_agent_runtime(%{name: "test", type: :claude}, cluster)
    end

    test "an explicit setting overrides the management cluster default" do
      cluster = insert(:cluster, self: true, allow_agents: false)

      {:error, _} = Agents.upsert_agent_runtime(%{name: "test", type: :claude}, cluster)
    end
  end

  describe "delete_agent_runtime/2" do
    test "clusters can delete their own agent runtimes" do
      cluster = insert(:cluster)
      runtime = insert(:agent_runtime, cluster: cluster)

      {:ok, del} = Agents.delete_agent_runtime(runtime.id, cluster)

      assert del.id == runtime.id
      refute refetch(runtime)
    end

    test "clusters cannot delete other's agent runtimes" do
      cluster = insert(:cluster)
      runtime = insert(:agent_runtime, cluster: insert(:cluster))

      {:error, _} = Agents.delete_agent_runtime(runtime.id, cluster)

      assert refetch(runtime)
    end

    test "cannot delete an agent runtime still referenced by a workbench" do
      cluster = insert(:cluster)
      runtime = insert(:agent_runtime, cluster: cluster)
      insert(:workbench, agent_runtime: runtime)

      {:error, %Ecto.Changeset{} = cs} = Agents.delete_agent_runtime(runtime.id, cluster)

      assert elem(cs.errors[:id], 0) =~ "workbenches"
      assert refetch(runtime)
    end
  end

  describe "create_agent_run/3" do
    test "users with permissions can create agent runs" do
      user = insert(:user)
      cluster = insert(:cluster)
      runtime = insert(:agent_runtime, cluster: cluster, create_bindings: [%{user_id: user.id}])

      {:ok, run} = Agents.create_agent_run(%{
        prompt: "hello world",
        mode: :write,
        repository: "https://github.com/pluralsh/console.git",
      }, runtime.id, user)

      assert run.runtime_id == runtime.id
      assert run.user_id == user.id
      assert run.mode == :write
      assert run.status == :pending

      assert_receive {:event, %PubSub.AgentRunCreated{item: ^run}}
    end

    test "it can create an agent run for a repository that is allowed" do
      user    = admin_user()
      cluster = insert(:cluster)
      runtime = insert(:agent_runtime, cluster: cluster, allowed_repositories: ["https://github.com/pluralsh/console.git"])

      {:ok, run} = Agents.create_agent_run(%{
        prompt: "hello world",
        mode: :write,
        repository: "https://github.com/pluralsh/console.git",
      }, runtime.id, user)

      assert run.runtime_id == runtime.id
      assert run.user_id == user.id
      assert run.mode == :write
      assert run.status == :pending

      assert_receive {:event, %PubSub.AgentRunCreated{item: ^run}}
    end

    test "it can create an agent run when submitting an ssh url against an https allowed list" do
      user    = admin_user()
      cluster = insert(:cluster)
      runtime = insert(:agent_runtime, cluster: cluster, allowed_repositories: ["https://github.com/pluralsh/console.git"])

      {:ok, run} = Agents.create_agent_run(%{
        prompt: "hello world",
        mode: :write,
        repository: "git@github.com:pluralsh/console.git",
      }, runtime.id, user)

      assert run.runtime_id == runtime.id
    end

    test "it can create an agent run when submitting an https url against an ssh allowed list" do
      user    = admin_user()
      cluster = insert(:cluster)
      runtime = insert(:agent_runtime, cluster: cluster, allowed_repositories: ["git@github.com:pluralsh/console.git"])

      {:ok, run} = Agents.create_agent_run(%{
        prompt: "hello world",
        mode: :write,
        repository: "https://github.com/pluralsh/console.git",
      }, runtime.id, user)

      assert run.runtime_id == runtime.id
    end

    test "it cannot create an agent run for a repository that is not allowed" do
      user    = admin_user()
      cluster = insert(:cluster)
      runtime = insert(:agent_runtime, cluster: cluster, allowed_repositories: ["https://github.com/pluralsh/console.git"])

      {:error, _} = Agents.create_agent_run(%{
        prompt: "hello world",
        repository: "https://github.com/pluralsh/plural.git",
      }, runtime.id, user)
    end

    test "users without permissions cannot create agent runs" do
      user = insert(:user)
      cluster = insert(:cluster)
      runtime = insert(:agent_runtime, cluster: cluster)

      {:error, _} = Agents.create_agent_run(%{
        prompt: "hello world",
        repository: "https://github.com/pluralsh/console.git",
      }, runtime.id, user)
    end

    test "it associates a workbench activity when activity is passed" do
      user = insert(:user)
      cluster = insert(:cluster)
      runtime = insert(:agent_runtime, cluster: cluster, create_bindings: [%{user_id: user.id}])
      job = insert(:workbench_job)
      activity = insert(:workbench_job_activity, workbench_job: job, type: :coding)

      {:ok, run} =
        Agents.create_agent_run(
          %{
            prompt: "hello world",
            mode: :write,
            repository: "https://github.com/pluralsh/console.git",
            activity: activity
          },
          runtime.id,
          user
        )

      assert Repo.get_by(WorkbenchJobActivityAgentRun,
               agent_run_id: run.id,
               workbench_job_activity_id: activity.id
             )

      assert %WorkbenchJobActivity{agent_run_id: run_agent_id, status: :running} =
               refetch(activity)

      assert run_agent_id == run.id

      assert_receive {:event, %PubSub.AgentRunCreated{item: ^run}}
    end
  end

  describe "update_agent_run/3" do
    test "clusters can update their own agent runs" do
      cluster = insert(:cluster)
      runtime = insert(:agent_runtime, cluster: cluster)
      run = insert(:agent_run, runtime: runtime)

      {:ok, updated} = Agents.update_agent_run(%{
        pod_reference: %{namespace: "ns", name: "name"},
        status: :running,
      }, run.id, cluster)

      assert updated.id == run.id
      assert updated.pod_reference.namespace == "ns"
      assert updated.pod_reference.name == "name"
      assert updated.status == :running
    end

    test "it ignores messages passed to run updates" do
      cluster = insert(:cluster)
      runtime = insert(:agent_runtime, cluster: cluster)
      run = insert(:agent_run, runtime: runtime)
      msg = insert(:agent_message, agent_run: run)

      {:ok, updated} = Agents.update_agent_run(%{
        pod_reference: %{namespace: "ns", name: "name"},
        status: :running,
        messages: [%{role: :user, message: "a message"}]
      }, run.id, cluster)

      assert updated.id == run.id
      assert updated.pod_reference.namespace == "ns"
      assert updated.pod_reference.name == "name"
      assert updated.status == :running

      [found] = Console.Repo.preload(updated, :messages, force: true).messages
      assert found.id == msg.id
    end

    test "clusters cannot update other's agent runs" do
      cluster = insert(:cluster)
      runtime = insert(:agent_runtime, cluster: insert(:cluster))
      run = insert(:agent_run, runtime: runtime)

      {:error, _} = Agents.update_agent_run(%{
        status: :running,
        pod_reference: %{namespace: "ns", name: "name"},
      }, run.id, cluster)
    end
  end

  describe "cancel_agent_run/2" do
    test "users can cancel their own agent runs" do
      user = insert(:user)
      runtime = insert(:agent_runtime, create_bindings: [%{user_id: user.id}])
      run = insert(:agent_run, runtime: runtime, user: user)

      {:ok, cancelled} = Agents.cancel_agent_run(run.id, user)

      assert cancelled.id == run.id
      assert cancelled.status == :cancelled
    end

    test "users cannot cancel other's agent runs" do
      user = insert(:user)
      runtime = insert(:agent_runtime, create_bindings: [%{user_id: user.id}])
      run = insert(:agent_run, runtime: runtime, user: insert(:user))

      {:error, _} = Agents.cancel_agent_run(run.id, user)
    end
  end

  describe "approve_agent_run/2" do
    test "users can approve their own pending approval agent runs" do
      user = insert(:user)
      runtime = insert(:agent_runtime, create_bindings: [%{user_id: user.id}])
      run = insert(:agent_run,
        runtime: runtime,
        user: user,
        approval: true,
        status: :pending_approval
      )

      {:ok, approved} = Agents.approve_agent_run(run.id, user)

      assert approved.id == run.id
      assert approved.approved_at
      assert_receive {:event, %PubSub.AgentRunUpdated{item: ^approved}}
    end

    test "users cannot approve other's agent runs" do
      user = insert(:user)
      runtime = insert(:agent_runtime, create_bindings: [%{user_id: user.id}])
      run = insert(:agent_run,
        runtime: runtime,
        user: insert(:user),
        approval: true,
        status: :pending_approval
      )

      {:error, _} = Agents.approve_agent_run(run.id, user)
    end

    test "users cannot approve runs that do not require approval" do
      user = insert(:user)
      runtime = insert(:agent_runtime, create_bindings: [%{user_id: user.id}])
      run = insert(:agent_run,
        runtime: runtime,
        user: user,
        approval: false,
        status: :pending_approval
      )

      assert {:error, "agent run does not require approval"} =
               Agents.approve_agent_run(run.id, user)
    end
  end

  describe "agent_pull_request/3" do
    test "it can create a pull request" do
      user    = insert(:user)
      runtime = insert(:agent_runtime, cluster: insert(:cluster))
      run     = insert(:agent_run, runtime: runtime, flow: insert(:flow), user: user)
      insert(:scm_connection, default: true)

      expect(Console.Deployments.Pr.Dispatcher, :pr, fn _, "a pr", "a body", "https://github.com/pluralsh/console.git", "main", "plrl/ai/pr-test" ->
        {:ok, %{url: "https://github.com/pr/url", title: "a pr"}}
      end)

      {:ok, pr} = Agents.agent_pull_request(%{
        title: "a pr",
        body: "a body",
        repository: "https://github.com/pluralsh/console.git",
        base: "main",
        head: "plrl/ai/pr-test",
        difficulty: %{type: :gitops, lines: 42}
      }, run.id, user)

      assert pr.status == :open
      assert pr.title == "a pr"
      assert pr.difficulty.type == :gitops
      assert pr.difficulty.lines == 42
      assert pr.flow_id == run.flow_id
      assert pr.agent_run_id == run.id
      updated = refetch(run)
      assert updated.branch == "main"
      assert updated.head_branch == "plrl/ai/pr-test"

      assert_receive {:event, %PubSub.PullRequestCreated{item: ^pr}}
    end

    test "it blocks pull requests for follow-up runs" do
      user = insert(:user)
      run = insert(:agent_run, user: user, followup: true)

      assert {:error, "follow up agent runs cannot create additional pull requests"} =
               Agents.agent_pull_request(%{
                 title: "a pr",
                 body: "a body",
                 repository: "https://github.com/pluralsh/console.git",
                 base: "main",
                 head: "plrl/ai/pr-test"
               }, run.id, user)
    end

    test "it blocks pull requests until runs requiring approval are approved" do
      user    = insert(:user)
      runtime = insert(:agent_runtime, cluster: insert(:cluster))
      run     = insert(:agent_run,
        runtime: runtime,
        flow: insert(:flow),
        user: user,
        approval: true,
        approved_at: nil
      )
      insert(:scm_connection, default: true)

      assert {:error, "agent run must be approved before creating a pull request"} =
               Agents.agent_pull_request(%{
                 title: "a pr",
                 body: "a body",
                 repository: "https://github.com/pluralsh/console.git",
                 base: "main",
                 head: "plrl/ai/pr-test"
               }, run.id, user)

      updated = refetch(run)
      assert updated.status == :pending_approval
      assert updated.branch == "main"
      assert updated.head_branch == "plrl/ai/pr-test"
    end

    test "it allows pull requests for approved runs" do
      user    = insert(:user)
      runtime = insert(:agent_runtime, cluster: insert(:cluster))
      run     = insert(:agent_run,
        runtime: runtime,
        flow: insert(:flow),
        user: user,
        approval: true,
        approved_at: Timex.now()
      )
      insert(:scm_connection, default: true)

      expect(Console.Deployments.Pr.Dispatcher, :pr, fn _, "a pr", "a body", "https://github.com/pluralsh/console.git", "main", "plrl/ai/pr-test" ->
        {:ok, %{url: "https://github.com/pr/url", title: "a pr"}}
      end)

      {:ok, pr} = Agents.agent_pull_request(%{
        title: "a pr",
        body: "a body",
        repository: "https://github.com/pluralsh/console.git",
        base: "main",
        head: "plrl/ai/pr-test"
      }, run.id, user)

      assert pr.status == :open
      assert pr.agent_run_id == run.id
    end

    test "it can create a pull request associated with a runs agent session" do
      user    = insert(:user)
      session = insert(:agent_session)
      runtime = insert(:agent_runtime, cluster: insert(:cluster))
      run     = insert(:agent_run, runtime: runtime, flow: insert(:flow), user: user, session: session)
      insert(:scm_connection, default: true)

      expect(Console.Deployments.Pr.Dispatcher, :pr, fn _, "a pr", "a body", "https://github.com/pluralsh/console.git", "main", "plrl/ai/pr-test" ->
        {:ok, %{url: "https://github.com/pr/url", title: "a pr"}}
      end)

      {:ok, pr} = Agents.agent_pull_request(%{
        title: "a pr",
        body: "a body",
        repository: "https://github.com/pluralsh/console.git",
        base: "main",
        head: "plrl/ai/pr-test"
      }, run.id, user)

      assert pr.status == :open
      assert pr.title == "a pr"
      assert pr.flow_id == run.flow_id
      assert pr.agent_run_id == run.id
      assert pr.session_id == session.id
    end

    test "it sets workbench_job_id when the agent run is linked to a job activity" do
      user = insert(:user)
      runtime = insert(:agent_runtime, cluster: insert(:cluster))

      run =
        insert(:agent_run,
          runtime: runtime,
          flow: insert(:flow),
          user: user
        )

      job = insert(:workbench_job)
      activity = insert(:workbench_job_activity, workbench_job: job)

      {:ok, _} =
        %WorkbenchJobActivityAgentRun{}
        |> WorkbenchJobActivityAgentRun.changeset(%{
          workbench_job_activity_id: activity.id,
          agent_run_id: run.id
        })
        |> Repo.insert()

      insert(:scm_connection, default: true)

      expect(Console.Deployments.Pr.Dispatcher, :pr, fn _, "a pr", "a body", "https://github.com/pluralsh/console.git",
                                                      "main", "plrl/ai/pr-test" ->
        {:ok, %{url: "https://github.com/pr/url", title: "a pr"}}
      end)

      {:ok, pr} =
        Agents.agent_pull_request(
          %{
            title: "a pr",
            body: "a body",
            repository: "https://github.com/pluralsh/console.git",
            base: "main",
            head: "plrl/ai/pr-test"
          },
          run.id,
          user
        )

      assert pr.workbench_job_id == job.id
      assert pr.agent_run_id == run.id
      assert_receive {:event, %PubSub.PullRequestCreated{item: ^pr}}
    end

    test "other users cannot create pull requests" do
      user = insert(:user)
      runtime = insert(:agent_runtime, cluster: insert(:cluster))
      run = insert(:agent_run, runtime: runtime, flow: insert(:flow), user: insert(:user))
      insert(:scm_connection, default: true)

      {:error, _} = Agents.agent_pull_request(%{
        title: "a pr",
        body: "a body",
        repository: "https://github.com/pluralsh/console.git",
        base: "main",
        head: "plrl/ai/pr-test"
      }, run.id, user)
    end

    test "it uses the runtime's bound scm connection" do
      user = insert(:user)
      default = insert(:scm_connection, default: true, token: "default-token")
      runtime_conn = insert(:scm_connection, name: "runtime-github", token: "runtime-token")
      runtime = insert(:agent_runtime, cluster: insert(:cluster), connection: runtime_conn)
      run = insert(:agent_run, runtime: runtime, flow: insert(:flow), user: user)

      expect(Console.Deployments.Pr.Dispatcher, :pr, fn conn, "a pr", "a body", _, "main", "plrl/ai/pr-test" ->
        assert conn.id == runtime_conn.id
        assert conn.token == "runtime-token"
        refute conn.id == default.id
        {:ok, %{url: "https://github.com/pr/url", title: "a pr"}}
      end)

      {:ok, pr} = Agents.agent_pull_request(%{
        title: "a pr",
        body: "a body",
        repository: "https://github.com/pluralsh/console.git",
        base: "main",
        head: "plrl/ai/pr-test"
      }, run.id, user)

      assert pr.agent_run_id == run.id
    end
  end

  describe "agent_pr_review/3" do
    test "publishes a typed review and saves its summary comment id" do
      connection = insert(:scm_connection, default: true)
      user = insert(:user)
      runtime = insert(:agent_runtime, cluster: insert(:cluster))
      run = insert(:agent_run, runtime: runtime, user: user, mode: :review)
      pr = insert(:pull_request, url: "https://github.com/pluralsh/console/pull/123")

      review =
        Review.new(%{
          url: pr.url,
          confidence: :b,
          summary: "Safe refactor",
          confidence_comment: "The behavior is covered by tests.",
          files: [%{filename: "lib/example.ex", summary: "Extracts a helper."}],
          comments: [
            %{
              filename: "lib/example.ex",
              line: 12,
              title: "Unhandled error",
              body: "Handle this error.",
              priority: :p1
            }
          ]
        })

      expect(Console.Deployments.Pr.Dispatcher, :agent_review, fn conn, found, ^review ->
        assert conn.id == connection.id
        assert found.id == pr.id
        assert is_nil(found.comment_id)
        {:ok, "review-1"}
      end)

      assert {:ok, updated} = Agents.agent_pr_review(review, run.id, user)
      assert updated.review_comment_id == "review-1"
      assert refetch(pr).review_comment_id == "review-1"
    end

    test "uses the saved comment id when updating a review summary" do
      insert(:scm_connection, default: true)
      user = insert(:user)
      run = insert(:agent_run, user: user, mode: :review)
      pr =
        insert(:pull_request,
          url: "https://github.com/pluralsh/console/pull/124",
          review_comment_id: "review-1"
        )

      review =
        Review.new(%{
          url: pr.url,
          confidence: :a,
          summary: "Ready to merge",
          confidence_comment: "No issues found."
        })

      expect(Console.Deployments.Pr.Dispatcher, :agent_review, fn _, found, ^review ->
        assert found.comment_id == "review-1"
        {:ok, "review-1"}
      end)

      assert {:ok, updated} = Agents.agent_pr_review(review, run.id, user)
      assert updated.review_comment_id == "review-1"
    end

    test "fetches and persists pull requests that are not yet recorded" do
      user = insert(:user)
      run = insert(:agent_run, user: user, mode: :review)
      connection = insert(:scm_connection, default: true)
      url = "https://github.com/pluralsh/console/pull/126"

      review =
        Review.new(%{
          url: url,
          confidence: :a,
          summary: "Ready to merge",
          confidence_comment: "No issues found."
        })

      expect(Console.Deployments.Pr.Dispatcher, :pr_details, fn conn, ^url ->
        assert conn.id == connection.id
        {:ok, %{title: "Agent review support", body: "Adds normalized reviews."}}
      end)

      expect(Console.Deployments.Pr.Dispatcher, :agent_review, fn _, found, ^review ->
        assert is_nil(found.id)
        assert found.url == url
        assert found.title == "Agent review support"
        assert found.body == "Adds normalized reviews."
        {:ok, "review-126"}
      end)

      assert {:ok, persisted} = Agents.agent_pr_review(review, run.id, user)
      assert persisted.id
      assert persisted.url == url
      assert persisted.title == "Agent review support"
      assert persisted.body == "Adds normalized reviews."
      assert persisted.review_comment_id == "review-126"
    end

    test "rejects non-review agent runs" do
      user = insert(:user)
      run = insert(:agent_run, user: user, mode: :write)

      review =
        Review.new(%{
          url: "https://github.com/pluralsh/console/pull/125",
          confidence: :a,
          summary: "Ready",
          confidence_comment: "No issues found."
        })

      assert {:error, "agent run must be in review mode"} =
               Agents.agent_pr_review(review, run.id, user)
    end
  end

  describe "scm_creds/2" do
    test "it uses the runtime's bound scm connection" do
      cluster = insert(:cluster, allow_agents: true)
      default = insert(:scm_connection, default: true, token: "default-token")
      runtime_conn = insert(:scm_connection,
        name: "runtime-github",
        token: "runtime-token",
        proxy: %ScmConnection.Proxy{url: "http://proxy.example.com:8080", noproxy: "github.internal"}
      )
      runtime = insert(:agent_runtime, cluster: cluster, connection: runtime_conn)
      run = insert(:agent_run, runtime: runtime)

      {:ok, creds} = Agents.scm_creds(run, cluster)

      assert creds.token == "runtime-token"
      assert creds.proxy.enabled
      assert creds.proxy.url == "http://proxy.example.com:8080"
      assert creds.proxy.noproxy == "github.internal"
      refute creds.token == default.token
      refute creds.expires_at
    end

    test "a run uses the first connection serving its repository, the runtime's own first" do
      cluster = insert(:cluster, allow_agents: true)
      base = insert(:scm_connection, name: "base", token: "base-token")
      other_github = insert(:scm_connection, name: "other-github", token: "other-github-token")
      gitlab = insert(:scm_connection, name: "gitlab", type: :gitlab, token: "gitlab-token")
      self_hosted = insert(:scm_connection, name: "self-hosted", type: :gitlab, token: "self-hosted-token", base_url: "https://git.example.com")
      runtime = insert(:agent_runtime, cluster: cluster, connection: base)
      for {conn, position} <- Enum.with_index([other_github, gitlab, self_hosted]),
        do: insert(:agent_runtime_scm_connection, runtime: runtime, connection: conn, position: position)

      token = fn repo ->
        {:ok, creds} = Agents.scm_creds(insert(:agent_run, runtime: runtime, repository: repo), cluster)
        creds.token
      end

      assert token.("https://github.com/pluralsh/console.git") == "base-token"
      assert token.("https://gitlab.com/pluralsh/console.git") == "gitlab-token"
      assert token.("git@gitlab.com:pluralsh/console.git") == "gitlab-token"
      assert token.("ssh://git@git.example.com:2222/team/app.git") == "self-hosted-token"
      # nothing serves it: the runtime's own, as before
      assert token.("https://bitbucket.org/team/app.git") == "base-token"
    end

    test "a runtime without its own connection searches the default first" do
      cluster = insert(:cluster, allow_agents: true)
      insert(:scm_connection, default: true, token: "default-token")
      gitlab = insert(:scm_connection, type: :gitlab, token: "gitlab-token")
      runtime = insert(:agent_runtime, cluster: cluster)
      insert(:agent_runtime_scm_connection, runtime: runtime, connection: gitlab, position: 0)

      {:ok, creds} = Agents.scm_creds(insert(:agent_run, runtime: runtime), cluster)
      assert creds.token == "default-token"

      {:ok, creds} = Agents.scm_creds(insert(:agent_run, runtime: runtime, repository: "https://gitlab.com/a/b.git"), cluster)
      assert creds.token == "gitlab-token"
    end

    test "github app tokens carry github's expiry" do
      cluster = insert(:cluster, allow_agents: true)
      {:ok, pem, _} = Console.keypair("console@plural.sh")
      inst_id = Ecto.UUID.generate()
      conn = insert(:scm_connection, token: nil, github: %{app_id: "123", installation_id: inst_id, private_key: pem})
      run = insert(:agent_run, runtime: insert(:agent_runtime, cluster: cluster, connection: conn))
      exp = DateTime.utc_now() |> DateTime.add(20, :minute) |> DateTime.truncate(:second)
      expect(Tentacat.App.Installations, :token, fn _, ^inst_id ->
        {:ok, %{"token" => "app-pat", "expires_at" => DateTime.to_iso8601(exp)}, %HTTPoison.Response{}}
      end)

      {:ok, creds} = Agents.scm_creds(run, cluster)

      assert creds.token == "app-pat"
      assert DateTime.compare(creds.expires_at, exp) == :eq
    end

    test "clusters not configured for agents get no scm credentials" do
      cluster = insert(:cluster)
      insert(:scm_connection, default: true, token: "default-token")
      run = insert(:agent_run, runtime: insert(:agent_runtime, cluster: cluster))

      {:error, msg} = Agents.scm_creds(run, cluster)
      assert msg == "this cluster has not been configured to support agent workloads"
    end
  end

  describe "update_todos/3" do
    test "users can update their own todos" do
      user = insert(:user)
      runtime = insert(:agent_runtime, create_bindings: [%{user_id: user.id}])
      run = insert(:agent_run, runtime: runtime, user: user)

      {:ok, updated} = Agents.update_todos([%{
        title: "a todo",
        description: "a description",
        done: false
      }], run.id, user)

      assert updated.id == run.id
      assert length(updated.todos) == 1
      assert hd(updated.todos).title == "a todo"
      assert hd(updated.todos).description == "a description"
      assert hd(updated.todos).done == false
    end

    test "non initiated users cannot update todos" do
      user = insert(:user)
      runtime = insert(:agent_runtime, create_bindings: [%{user_id: user.id}])
      run = insert(:agent_run, runtime: runtime, user: insert(:user))

      {:error, _} = Agents.update_todos([%{
        title: "a todo",
        description: "a description",
        done: false
      }], run.id, user)
    end
  end

  describe "update_analysis/3" do
    test "users can update their own analysis" do
      user = insert(:user)
      runtime = insert(:agent_runtime, create_bindings: [%{user_id: user.id}])
      run = insert(:agent_run, runtime: runtime, user: user)

      {:ok, updated} = Agents.update_analysis(%{
        summary: "a summary",
        analysis: "a analysis",
        bullets: ["a bullet"]
      }, run.id, user)

      assert updated.id == run.id
      assert updated.analysis.summary == "a summary"
      assert updated.analysis.analysis == "a analysis"
      assert updated.analysis.bullets == ["a bullet"]
    end

    test "non initiated users cannot update analysis" do
      user = insert(:user)
      runtime = insert(:agent_runtime, create_bindings: [%{user_id: user.id}])
      run = insert(:agent_run, runtime: runtime, user: insert(:user))

      {:error, _} = Agents.update_analysis(%{
        summary: "a summary",
        analysis: "a analysis",
        bullets: ["a bullet"]
      }, run.id, user)
    end
  end

  describe "#create_prompt/3" do
    test "it can create a prompt history record" do
      user = insert(:user)
      run = insert(:agent_run, user: user)

      {:ok, prompt} = Agents.create_prompt("a prompt", run.id, user)

      assert prompt.prompt == "a prompt"
      assert prompt.agent_run_id == run.id
      assert Repo.get(AgentPromptHistory, prompt.id)

      agent_prompt = Repo.get_by(AgentPrompt, agent_run_id: run.id)
      assert agent_prompt.prompt == "a prompt"

      agent_message = Repo.get_by(AgentMessage, agent_run_id: run.id)
      assert agent_message.message == "a prompt"
      assert agent_message.role == :user

      prompt_id = agent_prompt.id
      assert_receive {:event, %PubSub.AgentPromptCreated{item: %AgentPrompt{id: ^prompt_id}}}
    end

    test "it uses monotonic ids for prompt ordering" do
      user = insert(:user)
      run = insert(:agent_run, user: user)

      {:ok, first} = Agents.create_prompt("first prompt", run.id, user)
      {:ok, second} = Agents.create_prompt("second prompt", run.id, user)

      assert first.id < second.id
    end

    test "non initiated users cannot create prompts" do
      user = insert(:user)
      run = insert(:agent_run, user: insert(:user))

      {:error, _} = Agents.create_prompt("a prompt", run.id, user)
    end

    test "terminal runs are requeued to pending with followup when session uploads are enabled" do
      user = insert(:user)
      run = insert(:agent_run,
        user: user,
        status: :successful,
        error: "prior error",
        approved_at: Timex.now(),
        pod_reference: %{name: "agent-pod", namespace: "plrl-runtime"}
      )
      insert(:agent_run_upload, agent_run: run)
      insert(:agent_prompt, agent_run: run, prompt: "old queued prompt")

      stub(Console, :conf, fn :object_store -> true end)

      {:ok, prompt} = Agents.create_prompt("continue from here", run.id, user)

      assert prompt.prompt == "continue from here"
      requeued = refetch(run)
      assert requeued.status == :pending
      assert requeued.followup
      assert requeued.prompt == run.prompt
      assert is_nil(requeued.error)
      assert is_nil(requeued.approved_at)
      assert is_nil(requeued.pod_reference)

      prompts = AgentPrompt.for_run(run.id) |> Repo.all()
      assert length(prompts) == 1
      assert hd(prompts).prompt == "continue from here"
    end

    test "terminal runs cannot be requeued without object store" do
      user = insert(:user)
      run = insert(:agent_run, user: user, status: :failed)
      insert(:agent_run_upload, agent_run: run)

      stub(Console, :conf, fn :object_store -> false end)

      {:error, "object store is not enabled" <> _} =
        Agents.create_prompt("continue", run.id, user)
    end

    test "terminal runs cannot be requeued without a session upload" do
      user = insert(:user)
      run = insert(:agent_run, user: user, status: :cancelled)

      stub(Console, :conf, fn :object_store -> true end)

      {:error, "agent run has no uploaded session to restore"} =
        Agents.create_prompt("continue", run.id, user)
    end

    test "terminal runs cannot be requeued with an empty session upload" do
      user = insert(:user)
      run = insert(:agent_run, user: user, status: :failed)
      insert(:agent_run_upload, agent_run: run, session: %{file_name: "", updated_at: nil})

      stub(Console, :conf, fn :object_store -> true end)

      {:error, "agent run has no uploaded session to restore"} =
        Agents.create_prompt("continue", run.id, user)
    end

    test "review mode terminal runs cannot be requeued" do
      user = insert(:user)
      run = insert(:agent_run, user: user, status: :successful, mode: :review)
      insert(:agent_run_upload, agent_run: run)

      stub(Console, :conf, fn :object_store -> true end)

      {:error, "review mode agent runs cannot be reprompted"} =
        Agents.create_prompt("continue", run.id, user)
    end

    test "prompts queued after requeue are preserved" do
      user = insert(:user)
      run = insert(:agent_run, user: user, status: :successful)
      insert(:agent_run_upload, agent_run: run)

      stub(Console, :conf, fn :object_store -> true end)

      {:ok, _} = Agents.create_prompt("first follow-up", run.id, user)
      {:ok, _} = Agents.create_prompt("second follow-up", run.id, user)

      prompts =
        AgentPrompt.for_run(run.id)
        |> Repo.all()
        |> Enum.sort_by(& &1.seq)

      assert Enum.map(prompts, & &1.prompt) == ["first follow-up", "second follow-up"]
      assert refetch(run).status == :pending
      assert refetch(run).followup
    end
  end

  describe "share_agent_run/3" do
    test "it can share an agent run" do
      user = insert(:user)
      run = insert(:agent_run, user: user)

      {:ok, shared} = Agents.share_agent_run(run.id, true, user)

      assert shared.id == run.id
      assert shared.shared
    end

    test "it can unshare an agent run" do
      user = insert(:user)
      run = insert(:agent_run, user: user, shared: true)

      {:ok, unshared} = Agents.share_agent_run(run.id, false, user)

      assert unshared.id == run.id
      refute unshared.shared
    end

    test "you can't share other users agent runs" do
      user = insert(:user)
      run = insert(:agent_run)

      {:error, _} = Agents.share_agent_run(run.id, true, user)
    end

    test "you can't unshare other users threads" do
      user = insert(:user)
      run = insert(:agent_run, shared: true)

      {:error, _} = Agents.share_agent_run(run.id, false, user)
    end
  end

  describe "#agent_pull_request" do
    test "it can create and appropriately tie a pull request from an agent run" do
      user = insert(:user)
      session = insert(:agent_session)
      run = insert(:agent_run, user: user, session: session)
      insert(:scm_connection, type: :github, default: true)

      expect(Tentacat.Pulls, :create, fn _, "pluralsh", "console", %{
        head: "plrl/ai/pr-test",
        title: "a pr",
        body: "a body",
        base: "main"
      } ->
        {:ok, %{"html_url" => "https://github.com/pr/url", "user" => %{"login" => "pluralsh"}}, %HTTPoison.Response{}}
      end)

      {:ok, pr} = Agents.agent_pull_request(%{
        title: "a pr",
        body: "a body",
        repository: "https://github.com/pluralsh/console.git",
        base: "main",
        head: "plrl/ai/pr-test"
      }, run.id, user)

      assert pr.id
      assert pr.title == "a pr"
      assert pr.url == "https://github.com/pr/url"
      assert pr.agent_run_id == run.id
      assert pr.session_id == session.id
    end
  end

  describe "agent_run_uploads/3" do
    test "clusters can create uploads for their own agent runs" do
      cluster = insert(:cluster)
      runtime = insert(:agent_runtime, cluster: cluster)
      run = insert(:agent_run, runtime: runtime)

      stub(Console, :conf, fn :object_store -> true end)

      {:ok, upload} = Agents.agent_run_uploads(%{}, run.id, cluster)

      assert upload.agent_run_id == run.id
      assert is_nil(upload.session)
      assert is_nil(upload.screen_recording)
      assert is_nil(upload.patch)
    end

    test "nil attachment fields do not clear existing uploads" do
      cluster = insert(:cluster)
      runtime = insert(:agent_runtime, cluster: cluster)
      run = insert(:agent_run, runtime: runtime)
      existing = insert(:agent_run_upload, agent_run: run)

      stub(Console, :conf, fn :object_store -> true end)

      {:ok, upload} = Agents.agent_run_uploads(%{
        session: nil,
        screen_recording: nil,
        patch: nil
      }, run.id, cluster)

      assert upload.id == existing.id
      assert upload.patch.file_name == existing.patch.file_name
      assert upload.session.file_name == existing.session.file_name
    end

    test "clusters cannot create uploads for other's agent runs" do
      run = insert(:agent_run)

      stub(Console, :conf, fn :object_store -> true end)

      {:error, "clusters can only update their own agent runs"} =
        Agents.agent_run_uploads(%{}, run.id, insert(:cluster))
    end
  end

  describe "create_agent_message/3" do
    test "it can create an agent message" do
      runtime = insert(:agent_runtime)
      run = insert(:agent_run, runtime: runtime)

      {:ok, created} = Agents.create_agent_message(%{
        message: "a message",
        role: :user
      }, run.id, runtime.cluster)

      assert created.agent_run_id == run.id
      assert created.role == :user
      assert created.message == "a message"
      assert is_integer(created.seq)

      assert_receive {:event, %PubSub.AgentMessageCreated{item: ^created}}
    end

    test "clusters cannot create agent messages for other's runs" do
      run = insert(:agent_run)

      {:error, _} = Agents.create_agent_message(%{
        message: "a message",
        role: :user
      }, run.id, insert(:cluster))
    end
  end

  describe "message_output/2" do
    test "clusters can publish output for messages belonging to their agent runs" do
      cluster = insert(:cluster)
      runtime = insert(:agent_runtime, cluster: cluster)
      run = insert(:agent_run, runtime: runtime)
      message = insert(:agent_message, agent_run: run)

      assert {:ok, %AgentMessage.Stdout{} = output} =
               Agents.message_output(%{
                 message_id: message.id,
                 stdout: "command output",
                 stderr: "command error"
               }, cluster)

      assert output.message_id == message.id
      assert output.agent_run_id == run.id
      assert output.stdout == "command output"
      assert output.stderr == "command error"
      assert output.cluster.id == cluster.id

      assert_receive {:event, %PubSub.AgentMessageStdoutCreated{item: ^output}}
    end

    test "clusters cannot publish output for another cluster's agent run" do
      runtime = insert(:agent_runtime, cluster: insert(:cluster))
      run = insert(:agent_run, runtime: runtime)
      message = insert(:agent_message, agent_run: run)

      assert {:error, "clusters can only update their own agent runs"} =
               Agents.message_output(%{message_id: message.id, stdout: "command output"}, insert(:cluster))
    end
  end

  describe "update_agent_message/3" do
    test "it can update a long-running tool message" do
      runtime = insert(:agent_runtime)
      run = insert(:agent_run, runtime: runtime)

      message = insert(:agent_message,
        agent_run: run,
        metadata: %{tool: %{name: "shell", state: :running, input: "mix test"}}
      )

      {:ok, updated} = Agents.update_agent_message(%{
        message: message.message,
        role: message.role,
        metadata: %{
          started_at: ~U[2026-08-04 19:58:20.000000Z],
          completed_at: ~U[2026-08-04 20:00:00.000000Z],
          tool: %{name: "shell", state: :completed, input: "mix test", output: "0 failures"}
        }
      }, message.id, runtime.cluster)

      assert updated.metadata.started_at == ~U[2026-08-04 19:58:20.000000Z]
      assert updated.metadata.completed_at == ~U[2026-08-04 20:00:00.000000Z]
      assert updated.metadata.tool.state == :completed
      assert updated.metadata.tool.output == "0 failures"
      assert_receive {:event, %PubSub.AgentMessageUpdated{item: ^updated}}
    end

    test "it strips null bytes from message text and metadata" do
      runtime = insert(:agent_runtime)
      run = insert(:agent_run, runtime: runtime)
      message = insert(:agent_message, agent_run: run)

      assert {:ok, updated} =
               Agents.update_agent_message(
                 %{
                   message: "completed" <> <<0>>,
                   role: message.role,
                   metadata: %{
                     reasoning: %{text: "reason" <> <<0>>},
                     file: %{name: "output" <> <<0>>, text: "contents" <> <<0>>},
                     tool: %{
                       name: "shell" <> <<0>>,
                       state: :completed,
                       input: "mix test" <> <<0>>,
                       output: "0 failures" <> <<0>>
                     }
                   }
                 },
                 message.id,
                 runtime.cluster
               )

      assert updated.message == "completed"
      assert updated.metadata.reasoning.text == "reason"
      assert updated.metadata.file.name == "output"
      assert updated.metadata.file.text == "contents"
      assert updated.metadata.tool.name == "shell"
      assert updated.metadata.tool.input == "mix test"
      assert updated.metadata.tool.output == "0 failures"
    end
  end
end
