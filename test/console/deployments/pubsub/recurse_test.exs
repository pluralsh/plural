defmodule Console.Deployments.PubSub.RecurseTest do
  use Console.DataCase, async: true
  use Mimic
  alias Console.PubSub
  alias Console.Deployments.{Clusters, Services, Global, Stacks}
  alias Console.Deployments.Git.Discovery
  alias Console.PubSub.Consumers.Recurse

  describe "ServiceComponentsUpdated" do
    test "it will hard delete if no components left" do
      svc = insert(:service, deleted_at: Timex.now())

      event = %PubSub.ServiceComponentsUpdated{item: svc}
      {:ok, deleted} = Recurse.handle_event(event)

      assert deleted.id == svc.id
      refute refetch(deleted)

      assert_receive {:event, %PubSub.ServiceHardDeleted{item: ^deleted}}
    end

    test "it will ignore if there are components" do
      svc = insert(:service, deleted_at: Timex.now())
      insert(:service_component, service: svc)

      event = %PubSub.ServiceComponentsUpdated{item: svc}
      :ok = Recurse.handle_event(event)
    end

    test "it will ignore if the service is live" do
      svc = insert(:service)

      event = %PubSub.ServiceComponentsUpdated{item: svc}
      :ok = Recurse.handle_event(event)
    end
  end

  describe "GitRepositoryCreated" do
    test "it will create a new git agent" do
      git = insert(:git_repository, url: "https://github.com/pluralsh/plural.git")
      expect(Console.Deployments.Git.Discovery, :start, fn ^git -> {:ok, self()} end)

      event = %PubSub.GitRepositoryCreated{item: git}
      {:ok, pid} = Recurse.handle_event(event)

      assert is_pid(pid)
    end
  end

  describe "ServiceHardDeleted" do
    test "if the cluster is now drained, delete its management service" do
      user = admin_user()
      provider = insert(:cluster_provider)
      insert(:cluster, self: true)
      insert(:git_repository, url: "https://github.com/pluralsh/deployment-operator.git")

      {:ok, cluster} = Clusters.create_cluster(%{
        name: "test",
        version: "1.25",
        provider_id: provider.id,
        node_pools: [
          %{name: "pool", min_size: 1, max_size: 5, instance_type: "t5.large"}
        ]
      }, user)
      {:ok, _} = Clusters.delete_cluster(cluster.id, user)

      svc = insert(:service, cluster: cluster)
      {:ok, svc} = Console.Repo.delete(svc)

      event = %PubSub.ServiceHardDeleted{item: svc}
      {:ok, root} = Recurse.handle_event(event)

      assert root.id == cluster.service_id
      assert root.deleted_at
    end

    test "it will ignore clusters that are still draining" do
      user = admin_user()
      provider = insert(:cluster_provider)
      insert(:cluster, self: true)
      insert(:git_repository, url: "https://github.com/pluralsh/deployment-operator.git")

      {:ok, cluster} = Clusters.create_cluster(%{
        name: "test",
        version: "1.25",
        provider_id: provider.id,
        node_pools: [
          %{name: "pool", min_size: 1, max_size: 5, instance_type: "t5.large"}
        ]
      }, user)
      {:ok, _} = Clusters.delete_cluster(cluster.id, user)

      insert(:service, cluster: cluster)
      svc = insert(:service, cluster: cluster)
      {:ok, svc} = Console.Repo.delete(svc)

      event = %PubSub.ServiceHardDeleted{item: svc}
      {:draining, true} = Recurse.handle_event(event)
    end

    test "it will ignore non-deleted clusters" do
      user = admin_user()
      provider = insert(:cluster_provider)
      insert(:cluster, self: true)
      insert(:git_repository, url: "https://github.com/pluralsh/deployment-operator.git")

      {:ok, cluster} = Clusters.create_cluster(%{
        name: "test",
        version: "1.25",
        provider_id: provider.id,
        node_pools: [
          %{name: "pool", min_size: 1, max_size: 5, instance_type: "t5.large"}
        ]
      }, user)

      svc = insert(:service, cluster: cluster)
      {:ok, svc} = Console.Repo.delete(svc)

      event = %PubSub.ServiceHardDeleted{item: svc}
      {:cluster, found} = Recurse.handle_event(event)

      assert found.id == cluster.id
    end
  end

  describe "ServiceUpdated" do
    test "it will backfill sync all owned services" do
      bot("console")
      provider = insert(:cluster_provider)
      source = insert(:service, name: "source")
      global = insert(:global_service, service: source, provider: provider, tags: [%{name: "sync", value: "test"}])
      sync = insert(:cluster, provider: provider, tags: [%{name: "sync", value: "test"}])
      ignore1 = insert(:cluster, provider: provider)
      ignore2 = insert(:cluster, tags: [%{name: "sync", value: "test"}])

      event = %PubSub.ServiceUpdated{item: global.service, actor: insert(:user)}
      {:global, _} = Recurse.handle_event(event)

      refute Services.get_service_by_name(ignore1.id, "source")
      refute Services.get_service_by_name(ignore2.id, "source")

      synced = Services.get_service_by_name(sync.id, "source")
      refute Global.diff?(source, synced)
    end

    test "it will ignore if not a global service" do
      service = insert(:service)

      event = %PubSub.ServiceUpdated{item: service}
      :ok = Recurse.handle_event(event)
    end
  end

  describe "ClusterCreated" do
    test "it will apply global services" do
      bot("console")
      cluster = insert(:cluster, tags: [%{name: "test", value: "tag"}])
      global  = insert(:global_service, provider: cluster.provider, cascade: %{delete: true})
      global2 = insert(:global_service, tags: [%{name: "test", value: "tag"}])
      global3 = insert(:global_service)
      ignore  = insert(:global_service, tags: [%{name: "ignore", value: "tag"}])
      ignore1 = insert(:global_service, provider: insert(:cluster_provider))

      repo = insert(:git_repository)
      service_spec = %{repository_id: repo.id, git: %{ref: "main", folder: "runtime"}, name: "svc", namespace: "ns"}
      templated = insert(:global_service, template: service_spec)

      event = %PubSub.ClusterCreated{item: cluster}
      :ok = Recurse.handle_event(event)

      for gs <- [global, global2, global3],
        do: assert Services.get_service_by_name(cluster.id, gs.service.name)
      for gs <- [ignore, ignore1],
        do: refute Services.get_service_by_name(cluster.id, gs.service.name)

      res = Services.get_service_by_name(cluster.id, "svc")
      assert res.owner_id == templated.id
      assert res.name == "svc"
      assert res.namespace == "ns"
      assert res.repository_id == repo.id
      assert res.git.ref == "main"
      assert res.git.folder == "runtime"

      # run again to ensure idempotency
      :ok = Recurse.handle_event(event)

      for gs <- [global, global2, global3] do
        svc = Services.get_service_by_name(cluster.id, gs.service.name)
        assert svc
        refute svc.deleted_at
      end
      for gs <- [ignore, ignore1],
        do: refute Services.get_service_by_name(cluster.id, gs.service.name)

      res = Services.get_service_by_name(cluster.id, "svc")
      assert res.owner_id == templated.id
      assert res.name == "svc"
      assert res.namespace == "ns"
      assert res.repository_id == repo.id
      assert res.git.ref == "main"
      assert res.git.folder == "runtime"
      refute res.deleted_at
    end

    test "it will apply managed namespaces" do
      bot("console")
      repo = insert(:git_repository)
      service_spec = %{repository_id: repo.id, git: %{ref: "main", folder: "runtime"}}
      cluster = insert(:cluster, tags: [%{name: "test", value: "tag"}])
      mns1 = insert(:managed_namespace, target: %{tags: %{"test" => "tag"}}, service: service_spec)
      mns2 = insert(:managed_namespace, service: service_spec)
      ignore  = insert(:managed_namespace, target: %{tags: %{"not" => "matching"}}, service: service_spec)
      ignore1 = insert(:managed_namespace, target: %{distro: :aks})

      event = %PubSub.ClusterCreated{item: cluster}
      :ok = Recurse.handle_event(event)

      for mns <- [mns1, mns2],
        do: assert Services.get_service_by_name(cluster.id, "#{mns.name}-core")
      for mns <- [ignore, ignore1],
        do: refute Services.get_service_by_name(cluster.id, "#{mns.name}-core")
    end
  end

  describe "ClusterUpdated" do
    test "it will apply global services" do
      bot("console")
      cluster = insert(:cluster, tags: [%{name: "test", value: "tag"}])
      global  = insert(:global_service, provider: cluster.provider)
      global2 = insert(:global_service, tags: [%{name: "test", value: "tag"}])
      global3 = insert(:global_service)
      ignore  = insert(:global_service, tags: [%{name: "ignore", value: "tag"}], cascade: %{detach: true})
      ignore1 = insert(:global_service, provider: insert(:cluster_provider), cascade: %{delete: true})
      svc  = insert(:service, owner: ignore1, cluster: cluster)
      svc2 = insert(:service, owner: ignore, cluster: cluster)

      event = %PubSub.ClusterUpdated{item: cluster}
      :ok = Recurse.handle_event(event)

      for gs <- [global, global2, global3],
        do: assert Services.get_service_by_name(cluster.id, gs.service.name)
      for gs <- [ignore, ignore1],
        do: refute Services.get_service_by_name(cluster.id, gs.service.name)

      assert refetch(svc).deleted_at
      refute refetch(svc2)
    end

    test "it will apply managed namespaces" do
      bot("console")
      repo = insert(:git_repository)
      service_spec = %{repository_id: repo.id, git: %{ref: "main", folder: "runtime"}}
      cluster = insert(:cluster, tags: [%{name: "test", value: "tag"}])
      mns1 = insert(:managed_namespace, target: %{tags: %{"test" => "tag"}}, service: service_spec)
      mns2 = insert(:managed_namespace, service: service_spec)
      ignore  = insert(:managed_namespace, target: %{tags: %{"not" => "matching"}}, service: service_spec)
      ignore1 = insert(:managed_namespace, target: %{distro: :aks})

      event = %PubSub.ClusterUpdated{item: cluster}
      :ok = Recurse.handle_event(event)

      for mns <- [mns1, mns2],
        do: assert Services.get_service_by_name(cluster.id, "#{mns.name}-core")
      for mns <- [ignore, ignore1],
        do: refute Services.get_service_by_name(cluster.id, "#{mns.name}-core")
    end
  end

  describe "ClusterPinged" do
    test "it will apply global services" do
      bot("console")
      cluster = insert(:cluster, distro: :eks, tags: [%{name: "test", value: "tag"}])
      global  = insert(:global_service, provider: cluster.provider)
      global2 = insert(:global_service, tags: [%{name: "test", value: "tag"}])
      global3 = insert(:global_service, distro: :eks)
      ignore  = insert(:global_service, tags: [%{name: "ignore", value: "tag"}])
      ignore1 = insert(:global_service, provider: insert(:cluster_provider))
      ignore2 = insert(:global_service, distro: :gke)

      event = %PubSub.ClusterCreated{item: cluster}
      :ok = Recurse.handle_event(event)

      for gs <- [global, global2, global3],
        do: assert Services.get_service_by_name(cluster.id, gs.service.name)
      for gs <- [ignore, ignore1, ignore2],
        do: refute Services.get_service_by_name(cluster.id, gs.service.name)
    end
  end

  describe "GlobalServiceCreated" do
    test "it will schedule the global service for polling" do
      insert(:user, bot_name: "console", roles: %{admin: true})
      git = insert(:git_repository)
      cluster = insert(:cluster)
      admin = admin_user()

      {:ok, source} = create_service(%{
        name: "source",
        namespace: "my-service",
        repository_id: git.id,
        git: %{ref: "main", folder: "k8s"},
        configuration: [%{name: "name", value: "value"}]
      }, cluster, admin)

      global = insert(:global_service, service: source)

      event = %PubSub.GlobalServiceCreated{item: global}
      {:ok, updated} = Recurse.handle_event(event)

      assert updated.id == global.id
      assert updated.next_poll_at
    end
  end

  describe "ManagedNamespaceDeleted" do
    test "it will begin draining the managed namespace" do
      bot("console")
      mns = insert(:managed_namespace, deleted_at: Timex.now())
      instances = insert_list(3, :namespace_instance, namespace: mns)

      event = %PubSub.ManagedNamespaceDeleted{item: mns}
      Recurse.handle_event(event)

      for inst <- instances,
        do: assert refetch(inst.service).deleted_at
    end
  end

  describe "ManagedNamespaceCreated" do
    test "it will setup the managed namespace" do
      bot("console")
      repo = insert(:git_repository)
      mns = insert(:managed_namespace,
        target: %{tags: %{"test" => "tag"}},
        service: %{repository_id: repo.id, git: %{ref: "main", folder: "runtime"}}
      )
      clusters = insert_list(2, :cluster, tags: [%{name: "test", value: "tag"}])
      ignore = insert(:cluster)
      ignore2 = insert(:cluster, tags: [%{name: "ignore", value: "tag"}])

      event = %PubSub.ManagedNamespaceCreated{item: mns}
      :ok = Recurse.handle_event(event)

      services = for c <- clusters do
        svc = Services.get_service_by_name(c.id, "#{mns.name}-core")
        assert svc
        svc
      end

      instances = Console.Schema.Service.for_namespace(mns.id)
                  |> Console.Repo.all()
      assert ids_equal(services, instances)

      for c <- [ignore, ignore2],
        do: refute Services.get_service_by_name(c.id, "#{mns.name}-core")
    end
  end

  describe "StackCreated" do
    test "it will poll the stack" do
      stack = insert(:stack, git: %{folder: "terraform", ref: "main"})
      expect(Discovery, :sha, fn _, _ -> {:ok, "new-sha"} end)
      expect(Discovery, :changes, fn _, _, _, _ -> {:ok, ["terraform/main.tf"], "a commit message", "dev@example.com"} end)

      event = %PubSub.StackCreated{item: stack}
      {:ok, run} = Recurse.handle_event(event)

      assert run.stack_id == stack.id
      assert run.status == :queued
      assert run.cluster_id == stack.cluster_id
      assert run.repository_id == stack.repository_id
      assert run.git.ref == "new-sha"
    end
  end

  describe "StackUpdated" do
    test "it will poll the stack" do
      stack = insert(:stack, git: %{folder: "terraform", ref: "main"})
      expect(Discovery, :sha, fn _, _ -> {:ok, "new-sha"} end)
      expect(Discovery, :changes, fn _, _, _, _ -> {:ok, ["terraform/main.tf"], "a commit message", "dev@example.com"} end)

      event = %PubSub.StackUpdated{item: stack}
      {:ok, run} = Recurse.handle_event(event)

      assert run.stack_id == stack.id
      assert run.status == :queued
      assert run.cluster_id == stack.cluster_id
      assert run.repository_id == stack.repository_id
      assert run.git.ref == "new-sha"
    end
  end

  describe "PullRequestUpdated" do
    test "it records the stack run created for a merged stack pr" do
      repo = insert(:git_repository, pulled_at: Timex.shift(Timex.now(), seconds: -30))
      stack = insert(:stack, git: %{folder: "terraform", ref: "main"}, repository: repo)
      pr = insert(:pull_request, status: :merged, stack: stack)
      expect(Discovery, :sha, fn _, _ -> {:ok, "new-sha"} end)
      expect(Discovery, :changes, fn _, _, _, _ -> {:ok, ["terraform/main.tf"], "a commit message", "dev@example.com"} end)

      event = %PubSub.PullRequestUpdated{item: pr}
      {:ok, updated} = Recurse.handle_event(event)

      %{stack_run: run} = Repo.preload(updated, [:stack_run])
      assert run.stack_id == stack.id
      assert run.status == :queued
      assert run.cluster_id == stack.cluster_id
      assert run.repository_id == stack.repository_id
      assert run.git.ref == "new-sha"
      assert refetch(pr).stack_run_id == run.id
    end

    test "it queues a workbench verification prompt for a merged service pr" do
      bot("console")
      repo = insert(:git_repository, pulled_at: Timex.shift(Timex.now(), seconds: -30))
      service = insert(:service, repository: repo)
      user = insert(:user)
      workbench = insert(:workbench, read_bindings: [%{user_id: user.id}])
      job =
        insert(:workbench_job,
          workbench: workbench,
          user: user,
          modes: %Console.Schema.WorkbenchJob.Modes{verification: true}
        )

      pr =
        insert(:pull_request,
          status: :merged,
          url: "https://github.com/pluralsh/console/pull/10",
          service: service,
          workbench_job: job
        )

      expect(Discovery, :kick, fn %{id: repo_id} ->
        assert repo_id == repo.id
        :ok
      end)

      event = %PubSub.PullRequestUpdated{item: refetch(pr)}
      {:ok, kicked} = Recurse.handle_event(event)

      prompt =
        Console.Schema.QueuedPrompt.for_workbench_job(job.id)
        |> Repo.one!()

      assert kicked.id == service.id
      assert kicked.kick
      assert prompt.user_id == user.id
      assert prompt.prompt =~ "pull request #{pr.url} has been merged"
      assert prompt.prompt =~ "<plrl-service"
      assert prompt.prompt =~ ~s(item-id="#{service.id}")
      assert prompt.prompt =~ ~s(item-name="#{service.name}")
    end
  end

  describe "StackDeleted" do
    test "it will create a delete run" do
      stack = insert(:stack, deleted_at: Timex.now(), sha: "last-sha")

      event = %PubSub.StackDeleted{item: stack}
      {:ok, run} = Recurse.handle_event(event)

      assert run.git.ref == "last-sha"
      assert run.stack_id == stack.id
      assert run.message =~ "destroying stack #{stack.name}"
      assert run.destroy

      %{steps: steps} = Console.Repo.preload(run, [:steps])
      %{"init" => init, "destroy" => destroy} = Map.new(steps, & {&1.name, &1})
      assert init.cmd == "terraform"
      assert init.args == ["init", "-upgrade"]

      assert destroy.cmd == "terraform"
      assert destroy.args == ["destroy", "-auto-approve"]

      assert refetch(stack).delete_run_id == run.id
    end
  end

  describe "StackRunCompleted" do
    test "it can dequeue a stack run" do
      stack = insert(:stack)
      completed = insert(:stack_run, stack: stack, status: :successful)
      :timer.sleep(1)
      run = insert(:stack_run, stack: stack, status: :queued)

      event = %PubSub.StackRunCompleted{item: completed}
      {:ok, dequeued} = Recurse.handle_event(event)

      assert dequeued.id == run.id
      assert dequeued.status == :pending
    end

    test "it kicks the associated workbench for a successful stack run" do
      bot("console")
      stack = insert(:stack)
      completed = insert(:stack_run, stack: stack, status: :successful)
      job = insert(:workbench_job, modes: %Console.Schema.WorkbenchJob.Modes{verification: true})

      pr =
        insert(:pull_request,
          url: "https://github.com/pluralsh/console/pull/10",
          stack_run: completed,
          workbench_job: job
        )

      :timer.sleep(1)
      run = insert(:stack_run, stack: stack, status: :queued)

      event = %PubSub.StackRunCompleted{item: completed}
      {:ok, dequeued} = Recurse.handle_event(event)

      prompt =
        Console.Schema.QueuedPrompt.for_workbench_job(job.id)
        |> Repo.one!()

      assert dequeued.id == run.id
      assert prompt.prompt =~ "pull request #{pr.url} has been completed"
      assert DateTime.compare(prompt.dequeable_at, DateTime.utc_now()) in [:lt, :eq]
    end

    test "it can delete a stack if it is in deleting stack" do
      stack = insert(:stack, deleted_at: Timex.now(), sha: "last-sha")

      {:ok, run} = Stacks.create_run(stack, stack.sha)

      event = %PubSub.StackRunCompleted{item: %{run | status: :successful}}
      {:ok, deleted} = Recurse.handle_event(event)

      assert deleted.id == stack.id
      refute refetch(stack)
    end
  end

  describe "PreviewEnvironmentTemplateUpdated" do
    test "it will update the preview environment instances" do
      bot("console")
      template  = insert(:preview_environment_template,
        template: %{
          namespace: "test-preview",
          helm: %{values: Jason.encode!(%{replicaCount: 1})}
        }
      )
      instance  = insert(:preview_environment_instance, template: template)
      instance2 = insert(:preview_environment_instance, template: template)
      ignore = insert(:preview_environment_instance)

      event = %PubSub.PreviewEnvironmentTemplateUpdated{item: template}
      Recurse.handle_event(event)

      vals = Jason.decode!(Console.Schema.Service.Helm.values(Repo.preload(refetch(instance), :service).service.helm))
      assert vals["replicaCount"] == 1

      vals2 = Jason.decode!(Console.Schema.Service.Helm.values(Repo.preload(refetch(instance2), :service).service.helm))
      assert vals2["replicaCount"] == 1

      refute Repo.preload(refetch(ignore), :service).service.helm
    end
  end

  describe "PipelineGateUpdated" do
    test "it will broadcast a gate update" do
      bot("console")

      sentinel = insert(:sentinel)
      context = insert(:pipeline_context)
      gate = insert(:pipeline_gate, type: :sentinel, sentinel: sentinel, context: context)

      event = %PubSub.PipelineGateUpdated{item: gate}
      {:ok, updated} = Recurse.handle_event(event)

      assert updated.id == gate.id
      assert updated.sentinel_run_id
    end
  end

  describe "SentinelRunUpdated" do
    test "it will broadcast a gate update" do
      sentinel = insert(:sentinel)
      run = insert(:sentinel_run, status: :success)
      %{id: gate_id} = gate = insert(:pipeline_gate, type: :sentinel, sentinel: sentinel, sentinel_run: run)

      event = %PubSub.SentinelRunUpdated{item: run}
      {:ok, updated} = Recurse.handle_event(event)

      assert updated.id == gate.id
      assert updated.state == :open

      assert_receive {:event, %PubSub.PipelineGateUpdated{item: %{id: ^gate_id}}}
    end
  end

  describe "AgentRunCreated" do
    test "it starts an scm check for review-mode runs" do
      url = "https://github.com/pluralsh/console/pull/123"
      connection = insert(:scm_connection)
      runtime = insert(:agent_runtime, connection: connection)

      run =
        insert(:agent_run,
          runtime: runtime,
          mode: :review,
          status: :pending,
          followup_pr_url: url
        )

      expect(Console.Deployments.Pr.Dispatcher, :pr_details, fn conn, ^url ->
        assert conn.id == connection.id
        {:ok, %{title: "Review me", body: "", commit_sha: "head-sha"}}
      end)

      expect(Console.Deployments.Pr.Dispatcher, :commit_status, fn conn, found, nil, :running, attrs ->
        assert conn.id == connection.id
        assert is_nil(found.id)
        assert found.url == url
        assert attrs.sha == "head-sha"
        assert attrs.url == Console.url("/ai/agent-runs/#{run.id}")
        assert attrs.summary == "[View agent run](#{attrs.url})"
        {:ok, "check-123"}
      end)

      assert {:ok, updated} =
               Recurse.handle_event(%PubSub.AgentRunCreated{item: run})

      assert updated.check_id == "check-123"
      assert refetch(run).check_id == "check-123"
    end
  end

  describe "AgentRunUpdated" do
    test "it marks a review check successful when the run succeeds" do
      url = "https://github.com/pluralsh/console/pull/123"
      connection = insert(:scm_connection)
      runtime = insert(:agent_runtime, connection: connection)
      insert(:pull_request, url: url, commit_sha: "head-sha")

      run =
        insert(:agent_run,
          runtime: runtime,
          mode: :review,
          status: :successful,
          followup_pr_url: url,
          check_id: "check-123"
        )

      expect(Console.Deployments.Pr.Dispatcher, :commit_status, fn conn, _, "check-123", :successful, attrs ->
        assert conn.id == connection.id
        assert attrs.sha == "head-sha"
        {:ok, "check-123"}
      end)

      {:ok, recorded} =
        Recurse.handle_event(%PubSub.AgentRunUpdated{item: run})

      assert recorded.url == run.repository
    end

    test "it records successful repositories even when the review check fails" do
      url = "https://github.com/pluralsh/console/pull/125"
      repository = "https://github.com/pluralsh/check-failure.git"
      connection = insert(:scm_connection)
      runtime = insert(:agent_runtime, connection: connection)
      insert(:pull_request, url: url, commit_sha: "head-sha")

      run =
        insert(:agent_run,
          runtime: runtime,
          mode: :review,
          status: :successful,
          repository: repository,
          followup_pr_url: url,
          check_id: "check-125"
        )

      expect(Console.Deployments.Pr.Dispatcher, :commit_status, fn _, _, _, _, _ ->
        {:error, "check failed"}
      end)

      assert {:error, "check failed"} =
               Recurse.handle_event(%PubSub.AgentRunUpdated{item: run})

      assert Repo.get_by(Console.Schema.AgentRunRepository, url: repository)
    end

    test "it marks a review check failed when the run fails" do
      url = "https://github.com/pluralsh/console/pull/124"
      connection = insert(:scm_connection)
      runtime = insert(:agent_runtime, connection: connection)
      insert(:pull_request, url: url, commit_sha: "head-sha")

      run =
        insert(:agent_run,
          runtime: runtime,
          mode: :review,
          status: :failed,
          followup_pr_url: url,
          check_id: "check-124"
        )

      expect(Console.Deployments.Pr.Dispatcher, :commit_status, fn _, _, "check-124", :failed, _ ->
        {:ok, "check-124"}
      end)

      assert {:error, _} =
               Recurse.handle_event(%PubSub.AgentRunUpdated{item: run})
    end

    test "it cancels a review check when the run is cancelled" do
      url = "https://github.com/pluralsh/console/pull/126"
      connection = insert(:scm_connection)
      runtime = insert(:agent_runtime, connection: connection)
      insert(:pull_request, url: url, commit_sha: "head-sha")

      run =
        insert(:agent_run,
          runtime: runtime,
          mode: :review,
          status: :cancelled,
          followup_pr_url: url,
          check_id: "check-126"
        )

      expect(Console.Deployments.Pr.Dispatcher, :commit_status, fn _, _, "check-126", :cancelled, _ ->
        {:ok, "check-126"}
      end)

      assert {:error, _} =
               Recurse.handle_event(%PubSub.AgentRunUpdated{item: run})
    end

    test "it will record the repository for an agent run" do
      run = insert(:agent_run, status: :successful, repository: "https://github.com/pluralsh/console.git")

      event = %PubSub.AgentRunUpdated{item: run}
      {:ok, updated} = Recurse.handle_event(event)

      assert updated.url == "https://github.com/pluralsh/console.git"
      assert updated.last_used_at
    end

    test "it can update existing runs" do
      repo = insert(:agent_run_repository, url: "https://github.com/pluralsh/console.git")
      run = insert(:agent_run, status: :successful, repository: "https://github.com/pluralsh/console.git")

      event = %PubSub.AgentRunUpdated{item: run}
      {:ok, updated} = Recurse.handle_event(event)

      assert updated.id == repo.id
      assert updated.url == "https://github.com/pluralsh/console.git"
      assert updated.last_used_at != repo.last_used_at
    end

    test "it will ignore non-successful runs" do
      run = insert(:agent_run, status: :failed, repository: "https://github.com/pluralsh/console.git")

      event = %PubSub.AgentRunUpdated{item: run}
      {:error, _} = Recurse.handle_event(event)
    end
  end

  describe "WorkbenchJobActivityUpdated" do
    test "it requeues an inactive workbench job after an action is approved" do
      job = insert(:workbench_job, status: :failed)
      activity = insert(:workbench_job_activity, workbench_job: job, type: :function, status: :successful)

      :ok = Recurse.handle_event(%PubSub.WorkbenchJobActivityUpdated{item: activity})

      assert refetch(job).status == :pending
    end

    test "it ignores non-action activities" do
      job = insert(:workbench_job, status: :failed)
      activity = insert(:workbench_job_activity, workbench_job: job, type: :memo, status: :successful)

      :ok = Recurse.handle_event(%PubSub.WorkbenchJobActivityUpdated{item: activity})

      assert refetch(job).status == :failed
    end
  end

  describe "PolicySampled" do
    test "buffers a sampled policy evaluation" do
      policy = insert(:policy)
      input = %{"tool" => "kube_update", "namespace" => "production"}
      output = %{"deny" => [], "sample" => 0.5}

      expect(Console.Buffers.PolicyEvaluation, :submit, fn attrs ->
        assert attrs.policy_ids == [policy.id]
        assert attrs.input == input
        assert attrs.output == output
        :ok
      end)

      :ok = Recurse.handle_event(%PubSub.PolicySampled{
        ids: [policy.id],
        input: input,
        result: {:ok, output}
      })
    end

    test "ignores evaluations without a successful result" do
      reject(Console.Buffers.PolicyEvaluation, :submit, 1)

      :ok = Recurse.handle_event(%PubSub.PolicySampled{
        ids: [Ecto.UUID.generate()],
        input: %{},
        result: {:error, :failed}
      })
    end
  end
end


defmodule Console.Deployments.PubSub.RecurseSyncTest do
  use Console.DataCase, async: false
  use Mimic
  alias Console.PubSub
  alias Console.PubSub.Consumers.Recurse
  alias Console.Schema.{WorkbenchEval, WorkbenchJob}

  setup :set_mimic_global

  describe "PipelineStageUpdated" do
    test "it will attempt to apply pr automations" do
      insert(:user, bot_name: "console", roles: %{admin: true})

      conn = insert(:scm_connection, token: "some-pat")
      pra = insert(:pr_automation,
        identifier: "pluralsh/console",
        cluster: build(:cluster),
        connection: conn,
        updates: %{regexes: ["regex"], match_strategy: :any, files: ["file.yaml"], replace_template: "replace"}
      )

      svc = insert(:service)
      pipe = insert(:pipeline, name: "my-pipeline")
      ctx = insert(:pipeline_context, context: %{some: "context"})
      dev = insert(:pipeline_stage, pipeline: pipe, name: "dev", context: ctx)
      ss = insert(:stage_service, service: svc, stage: dev)
      insert(:promotion_criteria, stage_service: ss, pr_automation: pra)

      expect(Console.Deployments.Pipelines.Discovery, :context, fn stage -> {:ok, stage} end)
      event = %PubSub.PipelineStageUpdated{item: dev}
      {:ok, stage} = Recurse.handle_event(event)

      assert stage.id == dev.id
    end
  end

  describe "StackRunUpdated" do
    test "it will delegate stack run approval to ai if configured" do
      deployment_settings(ai: %{enabled: true, provider: :openai, openai: %{access_token: "key"}})
      model = Console.AI.Provider.defaults(:openai)[:model]
      bot = insert(:user, bot_name: "console", roles: %{admin: true})

      git = insert(:git_repository, url: "https://github.com/pluralsh/scaffolds.git")
      stack_run = insert(:stack_run,
        status: :pending_approval,
        type: :terraform,
        git: %{folder: "terraform", ref: "main"},
        repository: git,
        configuration: %{ai_approval: %{enabled: true, git: %{folder: "test", ref: "main"}, file: "contracts.yaml"}}
      )
      insert(:stack_state, plan: "terraform plan", run: stack_run)
      expect(ReqLLM, :generate_text, fn %{model: ^model}, _, _ ->
        Jason.encode!(%{
          object: "response",
          output: [
            %{
              type: "function_call",
              call_id: "call_123",
              id: "call_123",
              status: "completed",
              name: "approve_stack",
              arguments: Jason.encode!(%{
                reason: "approved",
                result: "approved"
              })
            }
          ]
        })
        |> ReqLLM.Response.decode_response("openai:#{model}")
      end)

      event = %PubSub.StackRunUpdated{item: stack_run}
      {:ok, updated} = Recurse.handle_event(event)

      assert updated.status == :pending_approval
      assert updated.approver_id == bot.id
      assert updated.approval_result.result == :approved
      assert updated.approval_result.reason == "approved"
    end
  end

  describe "AlertCreated" do
    test "creates monitor investigations with the monitor actor, prompt, and modes" do
      insert(:user, bot_name: "console", roles: %{admin: true})
      actor = insert(:user, roles: %{admin: true})
      workbench = insert(:workbench, bot_user: nil)

      monitor =
        insert(:monitor,
          workbench: workbench,
          user: actor,
          prompt: "Focus on the checkout deployment.",
          modes: %{plan: true, coding: %{review: true}}
        )

      alert =
        insert(:alert,
          monitor: monitor,
          workbench: workbench,
          project: workbench.project,
          title: "Checkout errors",
          message: "Error rate above threshold"
        )

      event = %PubSub.AlertCreated{item: %{alert | state_changed: true}}
      {:ok, job} = Recurse.handle_event(event)

      assert job.workbench_id == workbench.id
      assert job.user_id == actor.id
      assert job.alert_id == alert.id
      assert job.modes.plan
      assert job.modes.coding.review
      assert job.prompt =~ "Focus on the checkout deployment."
      assert_receive {:event, %PubSub.WorkbenchJobCreated{item: ^job}}
    end

    test "creates a workbench job owned by the workbench bot user when alert targets a workbench" do
      insert(:user, bot_name: "console", roles: %{admin: true})
      bot = insert(:user, roles: %{admin: true})
      workbench = insert(:workbench, bot_user: bot)
      alert =
        insert(:alert,
          workbench: workbench,
          workbench_webhook: insert(:workbench_webhook, workbench: workbench, user: bot),
          project: workbench.project,
          title: "High CPU",
          message: "CPU above 80%"
        )

      event = %PubSub.AlertCreated{item: %{alert | state_changed: true}}
      {:ok, job} = Recurse.handle_event(event)

      assert job.workbench_id == workbench.id
      assert job.prompt != nil
      assert job.status == :pending
      assert job.user_id == bot.id
      assert job.alert_id == alert.id
      assert_receive {:event, %PubSub.WorkbenchJobCreated{item: ^job}}
    end

    test "does not create a job when the workbench has no bot user" do
      insert(:user, bot_name: "console", roles: %{admin: true})
      workbench = insert(:workbench, bot_user: nil)
      alert =
        insert(:alert,
          workbench: workbench,
          project: workbench.project,
          workbench_webhook: insert(:workbench_webhook, workbench: workbench, user: nil),
          title: "No bot",
          message: "msg"
        )

      event = %PubSub.AlertCreated{item: %{alert | state_changed: true}}
      assert {:error, _} = Recurse.handle_event(event)

      refute_receive {:event, %PubSub.WorkbenchJobCreated{}}
    end
  end

  describe "ClusterInsight" do
    test "starts a remediation job for a qualifying component" do
      insert(:user, bot_name: "console", roles: %{admin: true})
      bot = insert(:user, roles: %{admin: true})
      workbench = insert(:workbench, bot_user: bot)
      cluster = insert(:cluster, remediation_workbench: workbench, remediation: %{min_priority: :high})
      insight = insert(:ai_insight, text: "Certificate is not ready", sha: "cert-sha")
      component = insert(:cluster_insight_component,
        cluster: cluster,
        priority: :critical,
        group: "cert-manager.io",
        version: "v1",
        kind: "Certificate",
        namespace: "cert-manager",
        name: "serving-cert",
        insight: insight
      )

      event = %PubSub.ClusterInsight{item: {cluster, insight}}
      {:ok, [job]} = Recurse.handle_event(event)

      assert job.workbench_id == workbench.id
      assert job.user_id == bot.id
      assert job.cluster_id == cluster.id
      assert job.prompt =~ "serving-cert"
      assert Console.Repo.reload!(component.insight).remediation_job_id == job.id
      assert_receive {:event, %PubSub.WorkbenchJobCreated{item: ^job}}
    end

    test "does nothing when the cluster has no remediation workbench" do
      cluster = insert(:cluster)
      insight = insert(:ai_insight, text: "Certificate is not ready", sha: "cert-sha")
      insert(:cluster_insight_component, cluster: cluster, priority: :critical, insight: insight)

      :ok = Recurse.handle_event(%PubSub.ClusterInsight{item: {cluster, insight}})

      refute_receive {:event, %PubSub.WorkbenchJobCreated{}}
    end
  end

  describe "IssueCreated" do
    test "creates a workbench job owned by the workbench bot user when issue targets a workbench" do
      insert(:user, bot_name: "console", roles: %{admin: true})
      bot = insert(:user, roles: %{admin: true})
      workbench = insert(:workbench, bot_user: bot)
      issue =
        insert(:issue,
          workbench: workbench,
          workbench_webhook: insert(:workbench_webhook, workbench: workbench, user: bot),
          title: "Bug in API",
          body: "The API returns 500 on invalid input"
        )

      event = %PubSub.IssueCreated{item: %{issue | status_changed: true}}
      {:ok, job} = Recurse.handle_event(event)

      assert job.workbench_id == workbench.id
      assert job.prompt != nil
      assert job.status == :pending
      assert job.user_id == bot.id
      assert job.issue_id == issue.id
      assert_receive {:event, %PubSub.WorkbenchJobCreated{item: ^job}}
    end

    test "does not create a job when the workbench has no bot user" do
      insert(:user, bot_name: "console", roles: %{admin: true})
      workbench = insert(:workbench, bot_user: nil)
      issue =
        insert(:issue,
          workbench: workbench,
          workbench_webhook: insert(:workbench_webhook, workbench: workbench),
          title: "No bot",
          body: "body"
        )

      event = %PubSub.IssueCreated{item: %{issue | status_changed: true}}
      assert {:error, _} = Recurse.handle_event(event)

      refute_receive {:event, %PubSub.WorkbenchJobCreated{}}
    end

    test "does nothing for an issue whose workbench webhook was deleted" do
      insert(:user, bot_name: "console", roles: %{admin: true})
      bot = insert(:user, roles: %{admin: true})
      workbench = insert(:workbench, bot_user: bot)
      hook = insert(:workbench_webhook, workbench: workbench, user: bot)
      issue = insert(:issue, workbench: workbench, workbench_webhook: hook, title: "Rolling alerts", body: "body")
      Console.Repo.delete!(hook)
      issue = Console.Repo.get!(Console.Schema.Issue, issue.id)
      assert issue.workbench_id == workbench.id
      refute issue.workbench_webhook_id

      event = %PubSub.IssueCreated{item: %{issue | status_changed: true}}
      assert {:error, _} = Recurse.handle_event(event)

      refute_receive {:event, %PubSub.WorkbenchJobCreated{}}
    end
  end

  describe "IssueUpdated" do
    test "creates a workbench job owned by the workbench bot user when issue status changes on a workbench" do
      insert(:user, bot_name: "console", roles: %{admin: true})
      bot = insert(:user, roles: %{admin: true})
      workbench = insert(:workbench, bot_user: bot)
      issue =
        insert(:issue,
          workbench: workbench,
          title: "Bug in API",
          body: "The API returns 500 on invalid input",
          workbench_webhook: insert(:workbench_webhook, workbench: workbench, user: bot)
        )

      event = %PubSub.IssueUpdated{item: %{issue | status_changed: true}}
      {:ok, job} = Recurse.handle_event(event)

      assert job.workbench_id == workbench.id
      assert job.prompt != nil
      assert job.status == :pending
      assert job.user_id == bot.id
      assert job.issue_id == issue.id
      assert_receive {:event, %PubSub.WorkbenchJobCreated{item: ^job}}
    end
  end

  describe "WorkbenchEvalResultCreated" do
    test "creates a bounded skill job when automation is enabled and the grade is below the threshold" do
      user = insert(:user)
      bot = insert(:user)
      project = insert(:project, read_bindings: [%{user_id: user.id}, %{user_id: bot.id}])
      workbench = insert(:workbench, project: project, bot_user: bot)

      eval =
        insert(:workbench_eval,
          workbench: workbench,
          automation: %WorkbenchEval.Automation{
            enabled: true,
            max_score: 8,
            max_skills: 12,
            instructions: "Focus on authoritative runbook queries."
          }
        )

      job = insert(:workbench_job, workbench: workbench, user: user, type: :job)
      result = insert(:workbench_eval_result, workbench_eval: eval, workbench_job: job, grade: 7)

      assert {:ok, %WorkbenchJob{} = skill_job} =
               Recurse.handle_event(%PubSub.WorkbenchEvalResultCreated{item: result})

      assert skill_job.type == :skill
      assert skill_job.referenced_job_id == job.id
      assert skill_job.user_id == bot.id
      assert skill_job.prompt =~ "below the configured automation threshold of 8"
      assert skill_job.prompt =~ "never exceed 12 total skills"
      assert skill_job.prompt =~ "Focus on authoritative runbook queries."
    end

    test "does not create a skill job at or above the threshold" do
      user = insert(:user)
      project = insert(:project, read_bindings: [%{user_id: user.id}])
      workbench = insert(:workbench, project: project)

      eval =
        insert(:workbench_eval,
          workbench: workbench,
          automation: %WorkbenchEval.Automation{enabled: true, max_score: 8, max_skills: 12}
        )

      job = insert(:workbench_job, workbench: workbench, user: user, type: :job)
      result = insert(:workbench_eval_result, workbench_eval: eval, workbench_job: job, grade: 8)

      assert :ok = Recurse.handle_event(%PubSub.WorkbenchEvalResultCreated{item: result})

      refute Repo.get_by(WorkbenchJob, type: :skill, referenced_job_id: job.id)
    end

    test "does not create a skill job when automation is disabled" do
      user = insert(:user)
      project = insert(:project, read_bindings: [%{user_id: user.id}])
      workbench = insert(:workbench, project: project)

      eval =
        insert(:workbench_eval,
          workbench: workbench,
          automation: %WorkbenchEval.Automation{enabled: false, max_skills: 12}
        )

      job = insert(:workbench_job, workbench: workbench, user: user, type: :job)
      result = insert(:workbench_eval_result, workbench_eval: eval, workbench_job: job, grade: 1)

      assert :ok = Recurse.handle_event(%PubSub.WorkbenchEvalResultCreated{item: result})

      refute Repo.get_by(WorkbenchJob, type: :skill, referenced_job_id: job.id)
    end
  end
end
