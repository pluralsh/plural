defmodule Console.Deployments.SentinelTest do
  use Console.DataCase, async: true
  alias Console.PubSub
  alias Console.Deployments.Sentinels
  alias Console.Schema.SentinelRunJob

  @run_event ~w(console sentinel run)a
  @job_event ~w(console sentinel run job)a

  setup do
    pid = self()
    handler = "sentinel-test-#{inspect(make_ref())}"
    :telemetry.attach_many(handler, [@run_event, @job_event], fn event, measurements, meta, _ ->
      send(pid, {:telemetry, event, measurements, meta})
    end, nil)
    on_exit(fn -> :telemetry.detach(handler) end)
  end

  describe "create_sentinel/2" do
    test "project writers can create a sentinel" do
      user = insert(:user)
      project = insert(:project, write_bindings: [%{user_id: user.id}])

      {:ok, sentinel} = Sentinels.create_sentinel(%{
        name: "test",
        checks: [%{type: :log, name: "test",configuration: %{log: %{namespace: "test", duration: "1h", query: "error"}}}],
        project_id: project.id,
      }, user)

      assert sentinel.project_id == project.id
      assert length(sentinel.checks) == 1
    end

    test "project readers cannot create a sentinel" do
      user = insert(:user)
      project = insert(:project, read_bindings: [%{user_id: user.id}])

      {:error, _} = Sentinels.create_sentinel(%{
        name: "test",
        checks: [%{type: :log, name: "test", configuration: %{log: %{namespace: "test", duration: "1h", query: "error"}}}],
        project_id: project.id,
      }, user)
    end
  end

  describe "global sentinels and cluster scoping" do
    defp log_check(cluster_id),
      do: %{type: :log, name: "test", configuration: %{log: %{cluster_id: cluster_id, namespaces: ["test"], duration: "1h", query: "error"}}}

    defp project_writer() do
      user = insert(:user)
      {user, insert(:project, write_bindings: [%{user_id: user.id}])}
    end

    defp global_writer() do
      {user, project} = project_writer()
      insert(:deployment_settings, write_bindings: [%{user_id: user.id}])
      {user, project}
    end

    test "project writers cannot create a global sentinel" do
      {user, project} = project_writer()

      {:error, msg} = Sentinels.create_sentinel(%{name: "test", global: true, checks: [log_check(nil)], project_id: project.id}, user)
      assert msg =~ "global"
    end

    test "global writers and admins can create a global sentinel" do
      {user, project} = global_writer()
      {:ok, sentinel} = Sentinels.create_sentinel(%{name: "test", global: true, checks: [log_check(nil)], project_id: project.id}, user)
      assert sentinel.global

      admin = insert(:user, roles: %{admin: true})
      {:ok, sentinel} = Sentinels.create_sentinel(%{name: "admin", global: true, checks: [log_check(nil)], project_id: project.id}, admin)
      assert sentinel.global
    end

    test "sentinels aren't global by default" do
      {user, project} = project_writer()
      {:ok, sentinel} = Sentinels.create_sentinel(%{name: "test", checks: [log_check(nil)], project_id: project.id}, user)
      refute sentinel.global
    end

    test "a sentinel's checks can only read from clusters in its project" do
      {user, project} = project_writer()
      mine = insert(:cluster, project: project)
      theirs = insert(:cluster, project: insert(:project))

      {:ok, _} = Sentinels.create_sentinel(%{name: "mine", checks: [log_check(mine.id)], project_id: project.id}, user)

      {:error, msg} = Sentinels.create_sentinel(%{name: "theirs", checks: [log_check(theirs.id)], project_id: project.id}, user)
      assert msg =~ theirs.id
      assert msg =~ "global"

      kube = %{type: :kubernetes, name: "kube", configuration: %{kubernetes: %{version: "v1", kind: "Secret", name: "x", cluster_id: theirs.id}}}
      {:error, _} = Sentinels.create_sentinel(%{name: "kube", checks: [kube], project_id: project.id}, user)
    end

    test "global sentinels can read from clusters in any project" do
      {user, project} = global_writer()
      theirs = insert(:cluster, project: insert(:project))

      {:ok, sentinel} = Sentinels.create_sentinel(%{name: "test", global: true, checks: [log_check(theirs.id)], project_id: project.id}, user)
      assert sentinel.global
    end

    test "project writers cannot update a global sentinel, or make one global" do
      {user, project} = project_writer()
      global = insert(:sentinel, project: project, global: true, checks: [log_check(nil)])
      local = insert(:sentinel, project: project, checks: [log_check(nil)])

      {:error, msg} = Sentinels.update_sentinel(%{description: "changed"}, global.id, user)
      assert msg =~ "global"
      {:error, _} = Sentinels.update_sentinel(%{global: true}, local.id, user)
      # nor can they quietly stop it being global, since it's still theirs to define while it is
      {:error, _} = Sentinels.update_sentinel(%{global: false}, global.id, user)

      {:ok, updated} = Sentinels.update_sentinel(%{description: "changed"}, local.id, user)
      assert updated.description == "changed"
    end

    test "global writers can update and promote sentinels" do
      {user, project} = global_writer()
      global = insert(:sentinel, project: project, global: true, checks: [log_check(nil)])
      local = insert(:sentinel, project: project, checks: [log_check(nil)])

      {:ok, updated} = Sentinels.update_sentinel(%{description: "changed"}, global.id, user)
      assert updated.description == "changed"
      {:ok, promoted} = Sentinels.update_sentinel(%{global: true}, local.id, user)
      assert promoted.global
    end

    test "an update can't point a project sentinel's checks at another project's cluster" do
      {user, project} = project_writer()
      theirs = insert(:cluster, project: insert(:project))
      sentinel = insert(:sentinel, project: project, checks: [log_check(nil)])

      {:error, _} = Sentinels.update_sentinel(%{checks: [log_check(theirs.id)]}, sentinel.id, user)
    end
  end

  describe "update_sentinel/3" do
    test "project writers can update a sentinel" do
      user = insert(:user)
      project = insert(:project, write_bindings: [%{user_id: user.id}])
      sentinel = insert(:sentinel, project: project)

      {:ok, sentinel} = Sentinels.update_sentinel(%{
        name: "test",
        checks: [%{type: :log, name: "test", configuration: %{log: %{namespace: "test", duration: "1h", query: "error"}}}],
        project_id: project.id,
      }, sentinel.id, user)

      assert sentinel.name == "test"
      assert length(sentinel.checks) == 1
      assert sentinel.project_id == project.id
    end

    test "project readers cannot update a sentinel" do
      user = insert(:user)
      project = insert(:project, read_bindings: [%{user_id: user.id}])
      sentinel = insert(:sentinel, project: project)

      {:error, _} = Sentinels.update_sentinel(%{
        name: "test",
        checks: [%{type: :log, name: "test",configuration: %{log: %{namespace: "test", duration: "1h", query: "error"}}}],
        project_id: project.id,
      }, sentinel.id, user)
    end
  end

  describe "delete_sentinel/2" do
    test "project writers can delete a sentinel" do
      user = insert(:user)
      project = insert(:project, write_bindings: [%{user_id: user.id}])
      sentinel = insert(:sentinel, project: project)

      {:ok, deleted} = Sentinels.delete_sentinel(sentinel.id, user)

      assert deleted.id == sentinel.id
      refute refetch(sentinel)
    end

    test "project readers cannot delete a sentinel" do
      user = insert(:user)
      project = insert(:project, read_bindings: [%{user_id: user.id}])
      sentinel = insert(:sentinel, project: project)

      {:error, _} = Sentinels.delete_sentinel(sentinel.id, user)

      assert refetch(sentinel)
    end
  end

  describe "run_sentinel/2" do
    test "project writers can run a sentinel" do
      user = insert(:user)
      project = insert(:project, write_bindings: [%{user_id: user.id}])
      sentinel = insert(:sentinel, project: project, checks: [
        %{type: :log, name: "test", configuration: %{log: %{namespace: "test", duration: "1h", query: "error"}}}
      ])

      {:ok, run} = Sentinels.run_sentinel(%{}, sentinel.id, user)

      assert run.sentinel_id == sentinel.id
      assert run.status == :pending
      assert length(run.checks) == 1

      assert refetch(sentinel).last_run_at
      assert_receive {:event, %PubSub.SentinelRunCreated{item: ^run}}

      {run_id, name} = {run.id, sentinel.name}
      assert_receive {:telemetry, @run_event, %{count: 1}, %{status: :pending, sentinel_run_id: ^run_id, sentinel: ^name}}
    end

    test "project readers can run a sentinel" do
      user = insert(:user)
      project = insert(:project, read_bindings: [%{user_id: user.id}])
      sentinel = insert(:sentinel, project: project, checks: [
        %{type: :log, name: "test", configuration: %{log: %{namespace: "test", duration: "1h", query: "error"}}}
      ])

      {:ok, run} = Sentinels.run_sentinel(%{}, sentinel.id, user)

      assert run.sentinel_id == sentinel.id
      assert run.status == :pending
      assert length(run.checks) == 1

      assert refetch(sentinel).last_run_at
      assert_receive {:event, %PubSub.SentinelRunCreated{item: ^run}}
    end

    test "it can run a sentinel with a crontab" do
      user = insert(:user)
      project = insert(:project, write_bindings: [%{user_id: user.id}])
      sentinel = insert(:sentinel, project: project, crontab: "*/5 * * * *")

      {:ok, run} = Sentinels.run_sentinel(%{}, sentinel, user)

      assert run.sentinel_id == sentinel.id

      assert refetch(sentinel).next_run_at
    end

    test "non project readers cannot run a sentinel" do
      user = insert(:user)
      project = insert(:project)
      sentinel = insert(:sentinel, project: project)

      {:error, _} = Sentinels.run_sentinel(%{}, sentinel, user)

      assert refetch(sentinel)
    end

    defp integration_sentinel(project, tags) do
      insert(:sentinel, project: project, checks: [
        %{
          type: :integration_test,
          name: "test",
          configuration: %{integration_test: %{format: :junit, job: %{namespace: "test"}, tags: tags, distro: :eks}}
        }
      ])
    end

    test "tag overrides narrow the clusters an integration test targets" do
      user = insert(:user)
      project = insert(:project, write_bindings: [%{user_id: user.id}])
      sentinel = integration_sentinel(project, %{"tier" => "dev"})

      {:ok, run} = Sentinels.run_sentinel(%{tags: %{"region" => "us", "tier" => "dev"}}, sentinel, user)

      [check] = run.checks
      assert check.configuration.integration_test.tags == %{"tier" => "dev", "region" => "us"}

      [sentinel_check] = refetch(sentinel).checks
      assert sentinel_check.configuration.integration_test.tags == %{"tier" => "dev"}
    end

    test "tag overrides can add the first tags to a test with none" do
      user = insert(:user)
      project = insert(:project, write_bindings: [%{user_id: user.id}])
      sentinel = integration_sentinel(project, nil)

      {:ok, run} = Sentinels.run_sentinel(%{tags: %{region: "us"}}, sentinel, user)
      assert hd(run.checks).configuration.integration_test.tags == %{"region" => "us"}
    end

    test "a tag override that disagrees with an existing tag is refused, rather than retargeting the test" do
      user = insert(:user)
      project = insert(:project, write_bindings: [%{user_id: user.id}])
      sentinel = integration_sentinel(project, %{"tier" => "dev"})

      {:error, %Ecto.Changeset{} = cs} = Sentinels.run_sentinel(%{tags: %{"tier" => "prod"}}, sentinel, user)
      {msg, _} = cs.errors[:tags]
      assert msg =~ "tier=prod"
      assert msg =~ "narrow"

      assert Console.Repo.aggregate(Console.Schema.SentinelRun, :count) == 0
      refute refetch(sentinel).last_run_at
    end

    test "overrides leave other checks alone" do
      user = insert(:user)
      project = insert(:project, write_bindings: [%{user_id: user.id}])
      sentinel = insert(:sentinel, project: project, checks: [
        %{type: :log, name: "log", configuration: %{log: %{namespaces: ["test"], duration: "1h", query: "error"}}}
      ])

      {:ok, run} = Sentinels.run_sentinel(%{tags: %{"tier" => "dev"}}, sentinel, user)
      assert [%{type: :log}] = run.checks
    end
  end

  describe "#spawn_jobs/2" do
    defp tagged_sentinel(project, opts \\ []) do
      insert(:sentinel, [
        project: project,
        checks: [%{
          type: :integration_test,
          name: "test",
          configuration: %{
            integration_test: %{
              format: :junit,
              job: %{namespace: "test"},
              tags: %{"tier" => "dev"},
              distro: :eks
            }
          }
        }]
      ] ++ opts)
    end

    test "it can create job runs in all matching clusters of the sentinel's project" do
      project = insert(:project)
      sentinel = tagged_sentinel(project)
      run = insert(:sentinel_run, sentinel: sentinel, checks: Console.mapify(sentinel.checks))
      clusters = insert_list(3, :cluster, project: project, distro: :eks, tags: [%{name: "tier", value: "dev"}])
      insert_list(2, :cluster, project: project, distro: :aks, tags: [%{name: "tier", value: "dev"}])
      insert_list(2, :cluster, project: project, distro: :eks, tags: [%{name: "tier", value: "prod"}])

      {:ok, 3} = Sentinels.spawn_jobs(run, "test")

      jobs = Repo.all(SentinelRunJob)

      assert MapSet.new(jobs, & &1.cluster_id)
             |> MapSet.equal?(MapSet.new(clusters, & &1.id))
      assert Enum.all?(jobs, & &1.sentinel_run_id == run.id)
      assert Enum.all?(jobs, & &1.job.namespace == "test")

      job_ids = MapSet.new(jobs, & &1.id)

      received_ids = for _ <- 1..3 do
        assert_receive {:event, %PubSub.SentinelRunJobCreated{item: %{id: id}}}
        id
      end

      assert MapSet.new(received_ids)
             |> MapSet.equal?(job_ids)

      {run_id, name} = {run.id, sentinel.name}
      handles = for _ <- 1..3 do
        assert_receive {:telemetry, @job_event, %{count: 1}, %{status: :pending, sentinel_run_id: ^run_id, cluster: handle, sentinel: ^name}}
        handle
      end

      assert MapSet.new(handles)
             |> MapSet.equal?(MapSet.new(clusters, & &1.handle))
    end

    test "a sentinel never runs jobs in clusters outside of its project, whatever they're tagged" do
      project = insert(:project)
      sentinel = tagged_sentinel(project)
      run = insert(:sentinel_run, sentinel: sentinel, checks: Console.mapify(sentinel.checks))
      mine = insert(:cluster, project: project, distro: :eks, tags: [%{name: "tier", value: "dev"}])
      # matching tags and distro, in the default project and in another one
      insert(:cluster, distro: :eks, tags: [%{name: "tier", value: "dev"}])
      insert(:cluster, project: insert(:project), distro: :eks, tags: [%{name: "tier", value: "dev"}])

      {:ok, 1} = Sentinels.spawn_jobs(run, "test")

      assert [%{cluster_id: id}] = Repo.all(SentinelRunJob)
      assert id == mine.id
    end

    test "a global sentinel runs jobs in matching clusters of every project" do
      project = insert(:project)
      sentinel = tagged_sentinel(project, global: true)
      run = insert(:sentinel_run, sentinel: sentinel, checks: Console.mapify(sentinel.checks))
      insert(:cluster, project: project, distro: :eks, tags: [%{name: "tier", value: "dev"}])
      insert(:cluster, distro: :eks, tags: [%{name: "tier", value: "dev"}])
      insert(:cluster, project: insert(:project), distro: :eks, tags: [%{name: "tier", value: "dev"}])
      insert(:cluster, project: insert(:project), distro: :eks, tags: [%{name: "tier", value: "prod"}])

      {:ok, 3} = Sentinels.spawn_jobs(run, "test")
    end

    test "a second spawn does not duplicate jobs for the same cluster" do
      project = insert(:project)
      sentinel = tagged_sentinel(project)
      run = insert(:sentinel_run, sentinel: sentinel, checks: Console.mapify(sentinel.checks))
      insert(:cluster, project: project, distro: :eks, tags: [%{name: "tier", value: "dev"}])

      {:ok, 1} = Sentinels.spawn_jobs(run, "test")
      {:ok, 0} = Sentinels.spawn_jobs(run, "test")

      assert Repo.aggregate(SentinelRunJob, :count) == 1
    end
  end

  describe "#update_sentinel_job/3" do
    test "it can save errors up to the maximum length" do
      cluster = insert(:cluster)
      job = insert(:sentinel_run_job, cluster: cluster, status: :running)

      error = String.duplicate("e", 2048)
      {:ok, updated} = Sentinels.update_sentinel_job(%{status: :failed, error: error}, job.id, cluster)
      assert refetch(updated).error == error

      {:error, _} = Sentinels.update_sentinel_job(%{error: error <> "e"}, job.id, cluster)
    end

    test "clusters can update their own run jobs" do
      cluster = insert(:cluster)
      job = insert(:sentinel_run_job, cluster: cluster)

      {:ok, updated} = Sentinels.update_sentinel_job(%{status: :success}, job.id, cluster)

      assert updated.status == :success
      assert updated.id == job.id

      assert_receive {:event, %PubSub.SentinelRunJobUpdated{item: ^updated}}

      {run_id, handle, name} = {job.sentinel_run_id, cluster.handle, job.sentinel_run.sentinel.name}
      assert_receive {:telemetry, @job_event, %{count: 1}, %{status: :success, sentinel_run_id: ^run_id, cluster: ^handle, sentinel: ^name}}

      {:error, _} = Sentinels.update_sentinel_job(%{status: :success}, job.id, insert(:cluster))
    end

    test "it only counts run jobs whose status changed" do
      cluster = insert(:cluster)
      job = insert(:sentinel_run_job, cluster: cluster, status: :running)

      {:ok, _} = Sentinels.update_sentinel_job(%{output: "some logs"}, job.id, cluster)

      run_id = job.sentinel_run_id
      refute_receive {:telemetry, @job_event, _, %{sentinel_run_id: ^run_id}}
    end
  end

  describe "#autokill/0" do
    test "it can autokill stalled sentinel runs" do
      run = insert(:sentinel_run, status: :pending, inserted_at: Timex.now() |> Timex.shift(hours: -2))
      fine = insert(:sentinel_run, status: :pending)

      Sentinels.autokill()

      assert refetch(run).status == :failed
      assert refetch(fine).status == :pending

      assert_receive {:event, %PubSub.SentinelRunUpdated{item: updated}}
      assert updated.id == run.id

      {run_id, fine_id, name} = {run.id, fine.id, run.sentinel.name}
      assert_receive {:telemetry, @run_event, %{count: 1}, %{status: :failed, sentinel_run_id: ^run_id, sentinel: ^name}}
      refute_receive {:telemetry, @run_event, _, %{sentinel_run_id: ^fine_id}}
    end
  end
end
