defmodule Console.Deployments.ServicesTest do
  use Console.DataCase, async: true
  use Mimic
  alias Console.PubSub
  alias Console.Deployments.Services

  describe "#create_service/3" do
    test "it can create a new service and initial revision" do
      cluster = insert(:cluster)
      user = admin_user()
      git = insert(:git_repository)

      {:ok, service} = Services.create_service(%{
        name: "my-service",
        namespace: "my-service",
        version: "0.0.1",
        repository_id: git.id,
        git: %{
          ref: "main",
          folder: "k8s"
        },
        configuration: [%{name: "name", value: "value"}]
      }, cluster.id, user)

      assert service.name == "my-service"
      assert service.namespace == "my-service"
      assert service.version == "0.0.1"
      assert service.cluster_id == cluster.id
      assert service.repository_id == git.id
      assert service.git.ref == "main"
      assert service.git.folder == "k8s"
      assert service.revision_id
      assert service.status == :stale

      %{revision: revision} = Console.Repo.preload(service, [:revision])
      assert revision.git.ref == service.git.ref
      assert revision.git.folder == service.git.folder

      {:ok, secrets} = Services.configuration(service)

      assert secrets["name"] == "value"

      assert_receive {:event, %PubSub.ServiceCreated{item: ^service}}
    end

    test "it can create a helm-based service and initial revision" do
      cluster = insert(:cluster)
      user = admin_user()

      expect(Kube.Client, :get_helm_repository, fn "helm-charts", "podinfo" -> {:ok, %Kube.HelmRepository{}} end)

      {:ok, service} = Services.create_service(%{
        name: "my-service",
        namespace: "my-service",
        version: "0.0.1",
        helm: %{
          chart: "podinfo",
          version: "5.0",
          repository: %{namespace: "helm-charts", name: "podinfo"},
        },
        configuration: [%{name: "name", value: "value"}]
      }, cluster.id, user)

      assert service.name == "my-service"
      assert service.namespace == "my-service"
      assert service.version == "0.0.1"
      assert service.cluster_id == cluster.id
      assert service.helm.chart == "podinfo"
      assert service.helm.version == "5.0"
      assert service.helm.repository.name == "podinfo"
      assert service.status == :stale

      %{revision: revision} = Console.Repo.preload(service, [:revision])
      assert revision.helm.chart == service.helm.chart
      assert revision.helm.version == service.helm.version

      {:ok, secrets} = Services.configuration(service)
      assert secrets["name"] == "value"

      assert_receive {:event, %PubSub.ServiceCreated{item: ^service}}
    end

    test "it can create a kustomize-based service and initial revision" do
      cluster = insert(:cluster)
      user = admin_user()

      {:ok, service} = Services.create_service(%{
        name: "my-service",
        namespace: "my-service",
        version: "0.0.1",
        kustomize: %{path: "path"},
        configuration: [%{name: "name", value: "value"}]
      }, cluster.id, user)

      assert service.name == "my-service"
      assert service.namespace == "my-service"
      assert service.version == "0.0.1"
      assert service.cluster_id == cluster.id
      assert service.kustomize.path == "path"
      assert service.status == :stale

      %{revision: revision} = Console.Repo.preload(service, [:revision])
      assert revision.kustomize.path == service.kustomize.path

      {:ok, secrets} = Services.configuration(service)
      assert secrets["name"] == "value"

      assert_receive {:event, %PubSub.ServiceCreated{item: ^service}}
    end

    test "you cannot create a service in a deleting cluster" do
      cluster = insert(:cluster, deleted_at: Timex.now())
      user = admin_user()
      git = insert(:git_repository)

      {:error, _} = Services.create_service(%{
        name: "my-service",
        namespace: "my-service",
        version: "0.0.1",
        repository_id: git.id,
        git: %{
          ref: "main",
          folder: "k8s"
        },
        configuration: [%{name: "name", value: "value"}]
      }, cluster.id, user)
    end

    test "you cannot create a service with an invalid helm url" do
      cluster = insert(:cluster)
      user = admin_user()

      {:error, _} = Services.create_service(%{
        name: "my-service",
        namespace: "my-service",
        helm: %{
          url: "pluralsh.github.io/bootstrap",
          chart: "stateless",
          version: "0.1.0",
        }
      }, cluster.id, user)
    end

    test "it respects rbac" do
      user = insert(:user)
      cluster = insert(:cluster, write_bindings: [%{user_id: user.id}])
      git = insert(:git_repository)

      {:ok, _} = Services.create_service(%{
        name: "my-service",
        namespace: "my-service",
        version: "0.0.1",
        repository_id: git.id,
        git: %{
          ref: "main",
          folder: "k8s"
        },
        configuration: [%{name: "name", value: "value"}]
      }, cluster.id, user)

      {:error, _} = Services.create_service(%{
        name: "another-service",
        namespace: "my-service",
        version: "0.0.1",
        repository_id: git.id,
        git: %{
          ref: "main",
          folder: "k8s"
        },
        configuration: [%{name: "name", value: "value"}]
      }, cluster.id, insert(:user))
    end

    test "you cannot import stacks you don't have access to" do
      user = insert(:user)
      cluster = insert(:cluster, write_bindings: [%{user_id: user.id}])
      git = insert(:git_repository)
      stack = insert(:stack)

      {:error, _} = Services.create_service(%{
        name: "my-service",
        namespace: "my-service",
        version: "0.0.1",
        repository_id: git.id,
        git: %{
          ref: "main",
          folder: "k8s"
        },
        imports: [%{stack_id: stack.id}],
        configuration: [%{name: "name", value: "value"}]
      }, cluster.id, user)
    end
  end

  describe "#update_service/3" do
    test "binding a service context requires read on it, but contexts already bound aren't rechecked" do
      user = insert(:user)
      cluster = insert(:cluster, write_bindings: [%{user_id: user.id}])
      git = insert(:git_repository)
      hidden = insert(:service_context, project: insert(:project))
      readable = insert(:service_context, project: insert(:project, read_bindings: [%{user_id: user.id}]))
      attrs = %{name: "svc", namespace: "svc", repository_id: git.id, git: %{ref: "main", folder: "k8s"}}

      {:error, _} = Services.create_service(Map.put(attrs, :context_bindings, [%{context_id: hidden.id}]), cluster.id, user)

      {:ok, svc} = Services.create_service(Map.put(attrs, :context_bindings, [%{context_id: readable.id}]), cluster.id, user)

      {:error, _} = Services.update_service(%{context_bindings: [%{context_id: readable.id}, %{context_id: hidden.id}]}, svc.id, user)
      assert [%{context_id: id}] = Console.Repo.preload(svc, [:context_bindings], force: true).context_bindings
      assert id == readable.id

      # bound by someone who can read it, the service's other writers can still edit the service
      {:ok, _} = Services.update_service(%{context_bindings: [%{context_id: readable.id}, %{context_id: hidden.id}]}, svc.id, admin_user())
      {:ok, _} = Services.update_service(%{git: %{ref: "master", folder: "k8s"}}, svc.id, user)
      {:ok, _} = Services.update_service(%{context_bindings: [%{context_id: hidden.id}]}, svc.id, user)
    end

    test "it will create a new revision of the service" do
      cluster = insert(:cluster)
      user = admin_user()
      git = insert(:git_repository)

      {:ok, service} = Services.create_service(%{
        name: "my-service",
        namespace: "my-service",
        version: "0.0.1",
        repository_id: git.id,
        git: %{
          ref: "main",
          folder: "k8s"
        },
        configuration: [%{name: "name", value: "value"}]
      }, cluster.id, user)

      {:ok, updated} = Services.update_service(%{
        git: %{
          ref: "master",
          folder: "k8s"
        },
        dependencies: [%{name: "deploy-operator"}],
        configuration: [%{name: "name", value: "other-value"}, %{name: "name2", value: "value"}]
      }, service.id, user)

      assert_receive {:event, %PubSub.ServiceUpdated{item: ^updated}}

      assert updated.name == "my-service"
      assert updated.namespace == "my-service"
      assert updated.version == "0.0.1"
      assert updated.cluster_id == cluster.id
      assert updated.repository_id == git.id
      assert updated.git.ref == "master"
      assert updated.git.folder == "k8s"
      assert updated.revision_id
      assert updated.status == :stale

      [dependency] = updated.dependencies
      assert dependency.name == "deploy-operator"

      %{revision: revision} = Console.Repo.preload(updated, [:revision])
      assert revision.git.ref == updated.git.ref
      assert revision.git.folder == updated.git.folder

      {:ok, secrets} = Services.configuration(updated)

      assert secrets["name"] == "other-value"
      assert secrets["name2"] == "value"

      [first, second] = Services.revisions(updated)

      assert first.id == revision.id
      assert second.git.ref == "main"
      assert second.git.folder == "k8s"
    end

    test "it can update the repository_id of a service" do
      cluster = insert(:cluster)
      user = admin_user()
      git = insert(:git_repository)
      new_git = insert(:git_repository)

      {:ok, service} = Services.create_service(%{
        name: "my-service",
        namespace: "my-service",
        version: "0.0.1",
        repository_id: git.id,
        git: %{
          ref: "main",
          folder: "k8s"
        },
        configuration: [%{name: "name", value: "value"}]
      }, cluster.id, user)

      assert service.repository_id == git.id

      {:ok, updated} = Services.update_service(%{
        repository_id: new_git.id,
      }, service.id, user)

      assert updated.repository_id == new_git.id
      assert updated.status == :stale
    end

    test "services still persist correct revisions on sparse updates" do
      cluster = insert(:cluster)
      user = admin_user()
      git = insert(:git_repository)

      {:ok, service} = Services.create_service(%{
        name: "my-service",
        namespace: "my-service",
        version: "0.0.1",
        repository_id: git.id,
        git: %{
          ref: "main",
          folder: "k8s"
        },
        configuration: [%{name: "name", value: "value"}]
      }, cluster.id, user)

      {:ok, updated} = Services.update_service(%{
        git: %{
          ref: "master",
        },
        configuration: [%{name: "name", value: "other-value"}, %{name: "name2", value: "value"}]
      }, service.id, user)

      %{revision: revision} = Console.Repo.preload(updated, [:revision])
      assert revision.git.ref == updated.git.ref
      assert revision.git.folder == updated.git.folder
    end

    test "you cannot update the cluster id of a service" do
      cluster = insert(:cluster)
      user = admin_user()
      git = insert(:git_repository)

      {:ok, service} = Services.create_service(%{
        name: "my-service",
        namespace: "my-service",
        version: "0.0.1",
        repository_id: git.id,
        git: %{
          ref: "main",
          folder: "k8s"
        },
        configuration: [%{name: "name", value: "value"}]
      }, cluster.id, user)

      {:error, _} = Services.update_service(%{
        cluster_id: insert(:cluster).id,
      }, service.id, user)
    end

    test "you cannot update the agent id of a service" do
      cluster = insert(:cluster)
      user = admin_user()
      git = insert(:git_repository)

      {:ok, service} = Services.create_service(%{
        name: "my-service",
        namespace: "my-service",
        version: "0.0.1",
        repository_id: git.id,
        agent_id: "agent-id",
        git: %{
          ref: "main",
          folder: "k8s"
        },
        configuration: [%{name: "name", value: "value"}]
      }, cluster.id, user)

      {:error, _} = Services.update_service(%{
        agent_id: "other-agent-id",
      }, service.id, user)
    end

    test "helm services can be updated" do
      cluster = insert(:cluster)
      user = admin_user()
      expect(Kube.Client, :get_helm_repository, fn _, _ -> {:ok, %Kube.HelmRepository{}} end)

      {:ok, service} = Services.create_service(%{
        name: "my-service",
        namespace: "my-service",
        version: "0.0.1",
        helm: %{
          chart: "chart",
          version: "0.1.0",
          repository: %{namespace: "ns", name: "name"}
        },
        configuration: [%{name: "name", value: "value"}]
      }, cluster.id, user)

      {:ok, updated} = Services.update_service(%{
        helm: %{
          chart: "chart",
          version: "0.1.1"
        },
      }, service.id, user)

      assert_receive {:event, %PubSub.ServiceUpdated{item: ^updated}}

      assert updated.name == "my-service"
      assert updated.namespace == "my-service"
      assert updated.version == "0.0.1"
      assert updated.helm.chart == "chart"
      assert updated.helm.version == "0.1.1"
      refute updated.git
      assert updated.revision_id
      assert updated.status == :stale

      %{revision: revision} = Console.Repo.preload(updated, [:revision])
      assert revision.helm.chart == updated.helm.chart
      assert revision.helm.version == updated.helm.version
    end

    test "it will respect rbac" do
      user = insert(:user)
      cluster = insert(:cluster, write_bindings: [%{user_id: user.id}])
      git = insert(:git_repository)

      {:ok, service} = Services.create_service(%{
        name: "my-service",
        namespace: "my-service",
        version: "0.0.1",
        repository_id: git.id,
        git: %{
          ref: "main",
          folder: "k8s"
        },
        configuration: [%{name: "name", value: "value"}]
      }, cluster.id, user)

      {:ok, _} = Services.update_service(%{
        git: %{
          ref: "master",
          folder: "k8s"
        },
        configuration: [%{name: "name", value: "other-value"}, %{name: "name2", value: "value"}]
      }, service.id, user)

      rando = insert(:user)
      {:error, _} = Services.update_service(%{
        git: %{
          ref: "master",
          folder: "k8s"
        },
        write_bindings: [%{user_id: rando.id}],
        configuration: [%{name: "name", value: "other-value"}, %{name: "name2", value: "value"}]
      }, service.id, rando)
    end
  end

  describe "#rollback/3" do
    test "it will set the current revision to a previous one" do
      user = insert(:user)
      cluster = insert(:cluster, write_bindings: [%{user_id: user.id}])
      git = insert(:git_repository)

      {:ok, service} = Services.create_service(%{
        name: "my-service",
        namespace: "my-service",
        version: "0.0.1",
        repository_id: git.id,
        git: %{
          ref: "main",
          folder: "k8s"
        },
        configuration: [%{name: "name", value: "value"}]
      }, cluster.id, user)

      {:ok, _} = Services.update_service(%{
        git: %{
          ref: "master",
          folder: "k8s"
        },
        configuration: [%{name: "name", value: "other-value"}, %{name: "name2", value: "value"}]
      }, service.id, user)

      {:ok, rollback} = Services.rollback(service.revision_id, service.id, user)

      assert rollback.revision_id == service.revision_id
      assert rollback.git.ref == "main"
      assert rollback.git.folder == "k8s"
      assert rollback.status == :stale

      {:ok, secrets} = Services.configuration(rollback)
      assert secrets["name"] == "value"

      assert_receive {:event, %PubSub.ServiceUpdated{item: ^rollback}}
    end

    test "it will not allow irrelevant revisions" do
      user = insert(:user)
      cluster = insert(:cluster, write_bindings: [%{user_id: user.id}])
      git = insert(:git_repository)

      {:ok, service} = Services.create_service(%{
        name: "my-service",
        namespace: "my-service",
        version: "0.0.1",
        repository_id: git.id,
        git: %{
          ref: "main",
          folder: "k8s"
        },
        configuration: [%{name: "name", value: "value"}]
      }, cluster.id, user)

      rev = insert(:revision)

      {:error, _} = Services.rollback(rev.id, service.id, user)
    end

    test "it will respect rbac" do
      user = insert(:user)
      cluster = insert(:cluster, write_bindings: [%{user_id: user.id}])
      git = insert(:git_repository)

      {:ok, service} = Services.create_service(%{
        name: "my-service",
        namespace: "my-service",
        version: "0.0.1",
        repository_id: git.id,
        git: %{
          ref: "main",
          folder: "k8s"
        },
        configuration: [%{name: "name", value: "value"}]
      }, cluster.id, user)

      {:ok, _} = Services.update_service(%{
        git: %{
          ref: "master",
          folder: "k8s"
        },
        configuration: [%{name: "name", value: "other-value"}, %{name: "name2", value: "value"}]
      }, service.id, user)

      {:error, _} = Services.rollback(service.revision_id, service.id, insert(:user))
    end
  end

  describe "#clone_service/2" do
    test "users can clone services" do
      user = insert(:user)
      git = insert(:git_repository)
      cluster = insert(:cluster, write_bindings: [%{user_id: user.id}])
      other = insert(:cluster, write_bindings: [%{user_id: user.id}])

      {:ok, svc} = Services.create_service(%{
        name: "my-service",
        namespace: "my-service",
        version: "0.0.1",
        repository_id: git.id,
        git: %{
          ref: "main",
          folder: "k8s"
        },
        configuration: [%{name: "name", value: "value"}, %{name: "name2", value: "value2"}]
      }, other.id, user)


      {:ok, clone} = Services.clone_service(%{
        name: "clone",
        namespace: "clone-namespace",
        configuration: [%{name: "name", value: "overwrite"}]
      }, svc.id, cluster.id, user)

      assert clone.name == "clone"
      assert clone.cluster_id == cluster.id
      assert clone.repository_id == svc.repository_id
      assert clone.git.ref == svc.git.ref
      assert clone.git.folder == svc.git.folder

      {:ok, secrets} = Services.configuration(clone)
      assert secrets["name"] == "overwrite"
      assert secrets["name2"] == "value2"
    end

    test "it respects rbac" do
      user = insert(:user)
      cluster = insert(:cluster)
      git = insert(:git_repository)
      other = insert(:cluster, write_bindings: [%{user_id: user.id}])

      {:ok, svc} = Services.create_service(%{
        name: "my-service",
        namespace: "my-service",
        version: "0.0.1",
        repository_id: git.id,
        git: %{ref: "main", folder: "k8s"},
        configuration: [%{name: "name", value: "value"}, %{name: "name2", value: "value2"}]
      }, other.id, user)

      {:error, _} = Services.clone_service(%{
        name: "clone",
        namespace: "clone-namespace",
        configuration: [%{name: "name", value: "overwrite"}]
      }, svc.id, cluster.id, user)
    end
  end

  describe "#delete_service/2" do
    test "users can delete services" do
      user = insert(:user)
      svc = insert(:service, write_bindings: [%{user_id: user.id}])

      {:ok, service} = Services.delete_service(svc.id, user)

      assert service.id == svc.id
      assert service.deleted_at

      assert_receive {:event, %PubSub.ServiceDeleted{item: ^service}}
    end

    test "it cannot delete a cluster service" do
      user = insert(:user)
      svc = insert(:service, write_bindings: [%{user_id: user.id}])
      insert(:cluster, service: svc)
      {:error, _} = Services.delete_service(svc.id, user)
    end

    test "it cannot delete a deploy operator" do
      user = insert(:user)
      svc = insert(:service, name: "deploy-operator", write_bindings: [%{user_id: user.id}])
      {:error, _} = Services.delete_service(svc.id, user)
    end

    test "it cannot delete protected services" do
      user = insert(:user)
      svc = insert(:service, protect: true, write_bindings: [%{user_id: user.id}])
      {:error, _} = Services.delete_service(svc.id, user)
    end
  end

  describe "#detach_service/2" do
    test "users can delete services" do
      user = insert(:user)
      svc = insert(:service, write_bindings: [%{user_id: user.id}])

      {:ok, service} = Services.detach_service(svc.id, user)

      assert service.id == svc.id
      refute refetch(service)

      assert_receive {:event, %PubSub.ServiceDeleted{item: ^service}}
    end

    test "users can detach a deleting service" do
      user = insert(:user)
      svc = insert(:service, write_bindings: [%{user_id: user.id}], deleted_at: Timex.now())

      {:ok, service} = Services.detach_service(svc.id, user)

      assert service.id == svc.id
      refute refetch(service)

      assert_receive {:event, %PubSub.ServiceDeleted{item: ^service}}
    end

    test "it cannot delete a cluster service" do
      user = insert(:user)
      svc = insert(:service, write_bindings: [%{user_id: user.id}])
      insert(:cluster, service: svc)
      {:error, _} = Services.detach_service(svc.id, user)
    end

    test "it cannot delete a deploy operator" do
      user = insert(:user)
      svc = insert(:service, name: "deploy-operator", write_bindings: [%{user_id: user.id}])
      {:error, _} = Services.detach_service(svc.id, user)
    end

    test "it cannot delete protected services" do
      user = insert(:user)
      svc = insert(:service, protect: true, write_bindings: [%{user_id: user.id}])
      {:error, _} = Services.detach_service(svc.id, user)
    end
  end

  describe "#merge_service/3" do
    test "it can merge config for a service" do
      user = insert(:user)
      git = insert(:git_repository)
      cluster = insert(:cluster, write_bindings: [%{user_id: user.id}])

      {:ok, svc} = Services.create_service(%{
        name: "my-service",
        namespace: "my-service",
        version: "0.0.1",
        repository_id: git.id,
        git: %{
          ref: "main",
          folder: "k8s"
        },
        configuration: [%{name: "name", value: "value"}, %{name: "name2", value: "value2"}]
      }, cluster.id, user)


      {:ok, merge} = Services.merge_service([
        %{name: "name", value: "overwrite"},
        %{name: "name2", value: nil}
      ], svc.id, user)

      assert merge.id == svc.id
      {:ok, secrets} = Services.configuration(merge)
      assert secrets["name"] == "overwrite"
      refute secrets["name2"]
    end

    test "those without access cannot merge" do
      user = insert(:user)
      git = insert(:git_repository)
      cluster = insert(:cluster, write_bindings: [%{user_id: user.id}])

      {:ok, svc} = Services.create_service(%{
        name: "my-service",
        namespace: "my-service",
        version: "0.0.1",
        repository_id: git.id,
        git: %{
          ref: "main",
          folder: "k8s"
        },
        configuration: [%{name: "name", value: "value"}, %{name: "name2", value: "value2"}]
      }, cluster.id, user)


      {:error, _} = Services.merge_service([%{name: "name", value: "overwrite"}], svc.id, insert(:user))
    end
  end

  describe "#prune_revisions/1" do
    test "it will prune old revisions" do
      user = insert(:user)
      cluster = insert(:cluster, write_bindings: [%{user_id: user.id}])
      git = insert(:git_repository)

      {:ok, service} = Services.create_service(%{
        name: "my-service",
        namespace: "my-service",
        version: "0.0.1",
        repository_id: git.id,
        git: %{
          ref: "main",
          folder: "k8s"
        },
        configuration: [%{name: "name", value: "value"}]
      }, cluster.id, user)

      {:ok, other} = Services.create_service(%{
        name: "other-service",
        namespace: "my-service",
        version: "0.0.1",
        repository_id: git.id,
        git: %{
          ref: "main",
          folder: "k8s"
        },
        configuration: [%{name: "name", value: "value"}]
      }, cluster.id, user)

      to_keep = Console.conf(:revision_history_limit) |> insert_list(:revision, service: service)
      to_kill = insert_list(3, :revision, service: service, inserted_at: Timex.now() |> Timex.shift(hours: -1))

      {:ok, 3} = Services.prune_revisions(service)

      for r <- to_keep,
        do: assert refetch(r)

      for r <- to_kill,
        do: refute refetch(r)

      %{revision: revision} = Console.Repo.preload(other, [:revision])
      assert refetch(other)
      assert refetch(revision)
    end
  end

  describe "#update_sha/3" do
    test "it will update service sha and its base revision" do
      user = insert(:user)
      cluster = insert(:cluster, write_bindings: [%{user_id: user.id}])
      git = insert(:git_repository)

      {:ok, service} = Services.create_service(%{
        name: "my-service",
        namespace: "my-service",
        version: "0.0.1",
        repository_id: git.id,
        git: %{
          ref: "main",
          folder: "k8s"
        },
        configuration: [%{name: "name", value: "value"}]
      }, cluster.id, user)

      {:ok, svc} = Services.update_sha(service, "test-sha", "commit message")

      assert svc.sha == "test-sha"
      assert svc.message == "commit message"
      %{revision: revision} = Console.Repo.preload(svc, [:revision])
      assert revision.sha == "test-sha"
      assert revision.message == "commit message"
    end
  end

  describe "#self_manage/2" do
    test "admins can convert their byok consoles to self-managed" do
      admin = admin_user()
      settings = deployment_settings(create_bindings: [%{user_id: admin.id}])
      insert(:cluster, self: true)

      {:ok, console} = Services.self_manage("value: bogus", admin)

      assert console.name == "console"
      assert console.namespace == "plrl-console"
      assert Console.Schema.Service.Helm.values(console.helm) == "value: bogus"
      assert console.git.ref == "master"
      assert console.git.folder == "charts/console"
      %{repository: repo} = Console.Repo.preload(console, [:repository])
      assert repo.url == "https://github.com/pluralsh/plural.git"

      assert refetch(settings).self_managed
    end
  end

  describe "#update_components/2" do
    test "it will update the k8s components w/in the service" do
      service = insert(:service)
      dependencies = for _ <- 1..3 do
        insert(:service_dependency, service: insert(:service, cluster: service.cluster), name: service.name)
      end
      ignore = [
        insert(:service_dependency, name: service.name),
        insert(:service_dependency, service: insert(:service, cluster: service.cluster)),
        insert(:service_dependency, service: insert(:service, cluster: service.cluster), status: :stale),
        insert(:service_dependency, name: service.name, service: insert(:service), status: :stale)
      ]

      {:ok, service} = Services.update_components(%{
        errors: [],
        components: [
          %{
            state: :running,
            synced: true,
            group: "networking.k8s.io",
            version: "v1",
            kind: "Ingress",
            namespace: "my-app",
            name: "api",
            content: %{desired: "some yaml"},
          },
          %{
            state: :running,
            synced: true,
            group: "networking.k8s.io",
            version: "v1",
            kind: "Ingress",
            namespace: nil,
            name: "api2"
          }
        ]
      }, service)

      %{components: components} = Console.Repo.preload(service, [:components])
      component = Enum.find(components, & &1.name == "api")
      assert component.state == :running
      assert component.synced
      assert component.group == "networking.k8s.io"
      assert component.version == "v1"
      assert component.kind == "Ingress"
      assert component.namespace == "my-app"
      assert component.name == "api"

      svc = refetch(service)
      assert svc.status == :healthy
      assert svc.component_status == "2 / 2"

      for dep <- dependencies do
        assert refetch(dep).status == :healthy
      end

      for dep <- ignore do
        refute refetch(dep).status == :healthy
      end

      assert_receive {:event, %PubSub.ServiceComponentsUpdated{item: ^service}}
      assert_receive {:event, %PubSub.ServiceDependenciesUpdated{item: found}}

      assert ids_equal(found, dependencies)

      :timer.sleep(:timer.seconds(1))
      {:ok, updated} = Services.update_components(%{
        errors: [],
        components: [
          %{
            state: :running,
            synced: true,
            group: "networking.k8s.io",
            version: "v1",
            kind: "Ingress",
            namespace: nil,
            name: "api2"
          },
          %{
            state: :running,
            synced: true,
            group: "networking.k8s.io",
            version: "v1",
            kind: "Ingress",
            namespace: "my-app",
            name: "api"
          }
        ]
      }, service.id)

      %{components: components} = Console.Repo.preload(updated, [:components])
      updated_component = Enum.find(components, & &1.name == "api")
      assert updated.updated_at == service.updated_at
      assert component.id == updated_component.id
    end

    test "a service with no components is healthy" do
      service = insert(:service, status: :stale)

      {:ok, service} = Services.update_components(%{errors: [], components: []}, service)

      svc = refetch(service)
      assert svc.status == :healthy
      assert svc.component_status == "0 / 0"
    end

    test "a service with no components still fails on errors" do
      service = insert(:service, status: :stale)

      {:ok, service} = Services.update_components(%{
        errors: [%{source: "sync", message: "folder is empty"}],
        components: []
      }, service)

      svc = refetch(service)
      assert svc.status == :failed
      assert svc.component_status == "0 / 0"
    end

    test "if a component is in error it will flag" do
      service = insert(:service)

      {:ok, service} = Services.update_components(%{
        components: [%{
          state: :failed,
          synced: true,
          group: "networking.k8s.io",
          version: "v1",
          kind: "Ingress",
          namespace: "my-app",
          name: "api"
        }]
      }, service)

      %{components: [component]} = Console.Repo.preload(service, [:components])
      assert component.state == :failed
      assert component.synced
      assert component.group == "networking.k8s.io"
      assert component.version == "v1"
      assert component.kind == "Ingress"
      assert component.namespace == "my-app"
      assert component.name == "api"

      svc = refetch(service)
      assert svc.status == :failed
      assert svc.component_status == "0 / 1"
      assert DateTime.before?(svc.ai_poll_at, DateTime.utc_now())

      assert_receive {:event, %PubSub.ServiceComponentsUpdated{item: ^service}}
    end

    test "if a it is using an incorrect revision, it won't change service status" do
      service = insert(:service, sha: "sasfda", status: :stale, revision: build(:revision))

      {:ok, service} = Services.update_components(%{
        revision_id: service.id, # should be service.revision_id
        sha: service.sha,
        components: [%{
          state: :running,
          synced: true,
          group: "networking.k8s.io",
          version: "v1",
          kind: "Ingress",
          namespace: "my-app",
          name: "api"
        }]
      }, service)

      %{components: [component]} = Console.Repo.preload(service, [:components])
      assert component.state == :running
      assert component.synced
      assert component.group == "networking.k8s.io"
      assert component.version == "v1"
      assert component.kind == "Ingress"
      assert component.namespace == "my-app"
      assert component.name == "api"

      svc = refetch(service)
      assert svc.status == :stale
      assert svc.component_status == "1 / 1"

      assert_receive {:event, %PubSub.ServiceComponentsUpdated{item: ^service}}
    end

    test "if a it is using an correct revision, it will change service status" do
      service = insert(:service, sha: "sasfda", status: :stale, revision: build(:revision))

      {:ok, service} = Services.update_components(%{
        revision_id: service.revision_id,
        sha: service.sha,
        components: [%{
          state: :running,
          synced: true,
          group: "networking.k8s.io",
          version: "v1",
          kind: "Ingress",
          namespace: "my-app",
          name: "api"
        }]
      }, service)

      %{components: [component]} = Console.Repo.preload(service, [:components])
      assert component.state == :running
      assert component.synced
      assert component.group == "networking.k8s.io"
      assert component.version == "v1"
      assert component.kind == "Ingress"
      assert component.namespace == "my-app"
      assert component.name == "api"

      svc = refetch(service)
      assert svc.status == :healthy
      assert svc.component_status == "1 / 1"

      assert_receive {:event, %PubSub.ServiceComponentsUpdated{item: ^service}}
    end

    test "it can persist dry run data" do
      service = insert(:service)

      {:ok, service} = Services.update_components(%{
        components: [%{
          state: :running,
          synced: true,
          group: "networking.k8s.io",
          version: "v1",
          kind: "Ingress",
          namespace: "my-app",
          name: "api",
          content: %{live: "some yaml", desired: "other yaml"}
        }]
      }, service)

      %{components: [component]} = Console.Repo.preload(service, [components: :content])
      assert component.content.live == "some yaml"
      assert component.content.desired == "other yaml"

      {:ok, service} = Services.update_components(%{
        components: [%{
          state: :running,
          synced: true,
          group: "networking.k8s.io",
          version: "v1",
          kind: "Ingress",
          namespace: "my-app",
          name: "api",
          content: %{live: "some yaml", desired: "new yaml"}
        }]
      }, service)

      %{components: [component]} = Console.Repo.preload(service, [components: :content])
      assert component.content.live == "some yaml"
      assert component.content.desired == "new yaml"
    end

    test "if a component is not synced it will remain stale" do
      service = insert(:service)

      {:ok, service} = Services.update_components(%{
        components: [%{
          state: nil,
          synced: false,
          group: "networking.k8s.io",
          version: "v1",
          kind: "Ingress",
          namespace: "my-app",
          name: "api"
        }]
      }, service)

      %{components: [component]} = Console.Repo.preload(service, [:components])
      refute component.synced
      assert component.group == "networking.k8s.io"
      assert component.version == "v1"
      assert component.kind == "Ingress"
      assert component.namespace == "my-app"
      assert component.name == "api"

      svc = refetch(service)
      assert svc.status == :stale
      assert svc.component_status == "0 / 1"

      assert_receive {:event, %PubSub.ServiceComponentsUpdated{item: ^service}}
    end

    test "it will persist errors if passed" do
      service = insert(:service)

      {:ok, service} = Services.update_components(%{
        components: [],
        errors: [%{message: "some error", source: "sync"}]
      }, service)

      assert service.status == :failed

      %{errors: [error]} = Console.Repo.preload(service, [:errors])
      assert error.message == "some error"
      assert error.source == "sync"
    end

    test "it will revert proceed state when relevant" do
      service = insert(:service, promotion: :proceed)

      {:ok, service} = Services.update_components(%{
        components: [%{
          state: :paused,
          synced: true,
          group: "networking.k8s.io",
          version: "v1",
          kind: "Ingress",
          namespace: "my-app",
          name: "api"
        }],
      }, service)

      assert refetch(service).promotion == :proceed

      {:ok, service} = Services.update_components(%{
        components: [%{
          state: :running,
          synced: true,
          group: "networking.k8s.io",
          version: "v1",
          kind: "Ingress",
          namespace: "my-app",
          name: "api"
        }],
      }, service)

      assert refetch(service).promotion == :ignore
    end

    test "it will persist api deprecations if found" do
      service = insert(:service)

      {:ok, service} = Services.update_components(%{
        components: [%{
          state: :running,
          synced: true,
          group: "extensions",
          version: "v1beta1",
          kind: "Ingress",
          namespace: "my-app",
          name: "api"
        }]
      }, service)

      %{components: [component]} = Console.Repo.preload(service, [components: :api_deprecations])
      assert component.group == "extensions"
      assert component.version == "v1beta1"

      [deprecation] = component.api_deprecations
      assert deprecation.deprecated_in == "v1.14.0"
      assert deprecation.removed_in == "v1.22.0"
      assert deprecation.replacement == "networking.k8s.io/v1"
      assert deprecation.blocking
    end

    test "it will persist deprecations even in the far future" do
      cluster = insert(:cluster, current_version: "1.23.0")
      service = insert(:service, cluster: cluster)

      {:ok, service} = Services.update_components(%{
        components: [%{
          state: :running,
          synced: true,
          group: "batch",
          version: "v1beta1",
          kind: "CronJob",
          namespace: "my-app",
          name: "api"
        }]
      }, service)

      %{components: [component]} = Console.Repo.preload(service, [components: :api_deprecations])
      assert component.group == "batch"
      assert component.version == "v1beta1"

      [deprecation] = component.api_deprecations
      assert deprecation.deprecated_in == "v1.21.0"
      assert deprecation.removed_in == "v1.25.0"
      assert deprecation.replacement == "batch/v1"
      refute deprecation.blocking
    end

    test "it can find non-k8s deprecations" do
      service = insert(:service)

      {:ok, service} = Services.update_components(%{
        components: [%{
          state: :running,
          synced: true,
          group: "cert-manager.io",
          version: "v1beta1",
          kind: "Issuer",
          namespace: "my-app",
          name: "issuer"
        }]
      }, service)

      %{components: [component]} = Console.Repo.preload(service, [components: :api_deprecations])
      assert component.group == "cert-manager.io"
      assert component.version == "v1beta1"

      [deprecation] = component.api_deprecations
      assert deprecation.deprecated_in == "v1.4.0"
      assert deprecation.removed_in == "v1.6.0"
      assert deprecation.replacement == "cert-manager.io/v1"
      refute deprecation.blocking
    end

    test "it will ignore api deprecations if not yet relevant" do
      cluster = insert(:cluster, version: "1.9")
      service = insert(:service, cluster: cluster)

      {:ok, service} = Services.update_components(%{
        components: [%{
          state: :running,
          synced: true,
          group: "extensions",
          version: "v1beta1",
          kind: "Ingress",
          namespace: "my-app",
          name: "api"
        }]
      }, service)

      %{components: [component]} = Console.Repo.preload(service, [components: :api_deprecations])
      assert component.group == "extensions"
      assert component.version == "v1beta1"
      assert component.api_deprecations == []
    end
  end

  describe "#save_context/3" do
    test "admins can save contexts" do
      {:ok, ctx} = Services.save_context(%{configuration: %{"some" => "config"}}, "my-context", admin_user())

      assert ctx.name == "my-context"
      assert ctx.configuration["some"] == "config"
    end

    test "project writers can save their own contexts" do
      user = insert(:user)
      project = insert(:project, write_bindings: [%{user_id: user.id}])

      {:ok, ctx} = Services.save_context(%{
        configuration: %{"some" => "config"},
        project_id: project.id
      }, "my-context", user)

      assert ctx.name == "my-context"
      assert ctx.configuration["some"] == "config"
    end

    test "nonadmins cannot save contexts" do
      {:error, _} = Services.save_context(%{configuration: %{"some" => "config"}}, "my-context", insert(:user))
    end
  end

  describe "#delete_context/3" do
    test "admins can save contexts" do
      ctx = insert(:service_context)
      {:ok, ctx} = Services.delete_context(ctx.id, admin_user())

      refute refetch(ctx)
    end

    test "nonadmins cannot save contexts" do
      ctx = insert(:service_context)
      {:error, _} = Services.delete_context(ctx.id, insert(:user))
    end
  end

  describe "#authorized/3" do
    test "it can authorize a user with read access for non-secret components" do
      user = insert(:user)
      service = insert(:service, read_bindings: [%{user_id: user.id}])
      component = insert(:service_component, service: service, kind: "ConfigMap")

      {:ok, _}    = Services.authorized(service, component, user)
      {:error, _} = Services.authorized(service, insert(:service_component), user)
    end

    test "it can authorize a user with read access for non-secret component children" do
      user = insert(:user)
      service = insert(:service, read_bindings: [%{user_id: user.id}])
      component = insert(:service_component, service: service, kind: "ConfigMap")
      child = insert(:service_component_child, component: component, kind: "ConfigMap")

      {:ok, _}    = Services.authorized(service, child, user)
      {:error, _} = Services.authorized(service, insert(:service_component_child), user)
    end

    test "only users with write access can access secrets" do
      user = insert(:user)
      reader = insert(:user)
      service = insert(:service, read_bindings: [%{user_id: reader.id}], write_bindings: [%{user_id: user.id}])
      component = insert(:service_component, service: service, kind: "Secret")
      child = insert(:service_component_child, component: component, kind: "Secret")

      {:ok, _}    = Services.authorized(service, component, user)
      {:error, _} = Services.authorized(service, component, reader)
      {:ok, _}    = Services.authorized(service, child, user)
      {:error, _} = Services.authorized(service, child, reader)
    end
  end
end

defmodule Console.Deployments.ServicesSyncTest do
  use Console.DataCase, async: false
  use Mimic
  alias Console.Deployments.{Services, Tar}

  describe "#docs/1" do
    @tag :skip
    test "it can fetch the docs for a given service" do
      git = insert(:git_repository, url: "https://github.com/pluralsh/console.git")
      service = insert(:service, repository: git, git: %{ref: "cd-scaffolding", folder: "example"})

      {:ok, [%{path: "test.md", content: content}]} = Services.docs(service)
      assert content == "hello world"
    end
  end

  describe "#proceed/1" do
    test "it will mark a service as being able to proceed and set status to stale" do
      user = insert(:user)
      service = insert(:service, status: :paused, write_bindings: [%{user_id: user.id}])

      {:ok, svc} = Services.proceed(service, user)

      assert svc.promotion == :proceed
      assert svc.status == :paused
    end

    test "non-writers cannot proceed services" do
      user = insert(:user)
      service = insert(:service, status: :paused)

      {:error, _} = Services.proceed(service, user)
    end
  end

  describe "#request_manifests/2" do
    test "an admin can request manifests" do
      service = insert(:service)

      {:ok, found} = Services.request_manifests(service.id, admin_user())

      assert_receive {:event, %Console.PubSub.ServiceManifestsRequested{item: ^found}}
    end
  end

  describe "#tarstream/1" do
    test "it can fetch a chart for a helm service" do
      svc = insert(:service, helm: %{chart: "podinfo", version: "5.0", repository: %{name: "podinfo", namespace: "helm-charts"}})
      name = Console.Deployments.Helm.Charts.chart_name("podinfo", "podinfo", "5.0")
      expect(Kube.Client, :get_helm_chart, fn "helm-charts", ^name -> {:ok, %Kube.HelmChart{
        spec: %Kube.HelmChart.Spec{chart: "podinfo"},
        status: %Kube.HelmChart.Status{
          artifact: %Kube.HelmChart.Status.Artifact{digest: "sha", url: "https://stefanprodan.github.io/podinfo/podinfo-6.5.3.tgz"}
        }
      }} end)

      {:ok, f} = Services.tarstream(svc)
      {:ok, content} = Tar.tar_stream(f)
      content = Map.new(content)
      assert content["Chart.yaml"]

      assert refetch(svc).sha == "sha"
    end

    test "it can fetch a chart for a helm service by url" do
      svc = insert(:service,
        helm: %{
          url: "https://stefanprodan.github.io/podinfo",
          chart: "podinfo",
          version: "6.5.2"
        }
      )

      {:ok, f} = Services.tarstream(svc)
      {:ok, content} = Tar.tar_stream(f)
      content = Map.new(content)
      assert content["Chart.yaml"]

      assert refetch(svc).sha == "98eeab2a630dbe6605266b635d0dfa0ce595bfe019b843f628c775ed1c588838"
    end

    test "it can splice in a new values.yaml.tpl" do
      git = insert(:git_repository, url: "https://github.com/pluralsh/console.git")
      svc = insert(:service, helm: %{values: "value: test"}, repository: git, git: %{ref: "master", folder: "charts/console"})

      {:ok, f} = Services.tarstream(svc)
      {:ok, content} = Tar.tar_stream(f)

      content = Map.new(content)
      assert content["Chart.yaml"] =~ "console"
      # assert content["values.yaml.liquid"] == "value: test"
      assert content["values.yaml.static"] == "value: test"
    end

    test "it can support multiple sources" do
      git = insert(:git_repository, url: "https://github.com/pluralsh/console.git")
      svc = insert(:service,
        repository: git,
        git: %{ref: "master", folder: "test-apps/helm-values"},
        helm: %{
          chart: "podinfo",
          version: "5.0",
          repository: %{name: "podinfo", namespace: "helm-charts"},
          values_files: ["values-podinfo.yaml"]
        }
      )

      name = Console.Deployments.Helm.Charts.chart_name("podinfo", "podinfo", "5.0")
      expect(Kube.Client, :get_helm_chart, fn "helm-charts", ^name -> {:ok, %Kube.HelmChart{
        spec: %Kube.HelmChart.Spec{chart: "podinfo"},
        status: %Kube.HelmChart.Status{
          artifact: %Kube.HelmChart.Status.Artifact{digest: "sha", url: "https://stefanprodan.github.io/podinfo/podinfo-6.5.3.tgz"}
        }
      }} end)

      {:ok, f} = Services.tarstream(svc)
      {:ok, content} = Tar.tar_stream(f)
      content = Map.new(content)

      assert content["values-podinfo.yaml"] =~ "tag: 6.0.0"
    end

    test "it can support multiple git sources" do
      git = insert(:git_repository, url: "https://github.com/pluralsh/console.git")
      svc = insert(:service,
        repository: git,
        git: %{ref: "master", folder: "test-apps/helm-values"},
        helm: %{
          repository_id: git.id,
          git: %{ref: "master", folder: "charts/console"},
          values_files: ["values-podinfo.yaml"]
        }
      )

      {:ok, f} = Services.tarstream(svc)
      {:ok, content} = Tar.tar_stream(f)
      content = Map.new(content)

      assert content["Chart.yaml"] =~ "console"
      assert content["values.yaml"]
      assert content["values-podinfo.yaml"] =~ "tag: 6.0.0"
    end

    test "it can support the sources field" do
      git = insert(:git_repository, url: "https://github.com/pluralsh/console.git")
      git2 = insert(:git_repository, url: "https://github.com/pluralsh/deployment-operator.git")
      svc = insert(:service,
        sources: [
          %{path: "overrides", repository_id: git.id, git: %{ref: "master", folder: "test-apps/helm-values"}},
          %{path: "docs", repository_id: git2.id, git: %{ref: "main", folder: "charts/deployment-operator/docs"}}
        ],
        helm: %{
          url: "https://pluralsh.github.io/bootstrap",
          chart: "stateless",
          version: "0.1.0"
        }
      )

      {:ok, f} = Services.tarstream(svc)
      {:ok, content} = Tar.tar_stream(f)
      content = Map.new(content)

      assert content["Chart.yaml"] =~ "stateless"
      assert content["values.yaml"]
      assert content["overrides/values-podinfo.yaml"] =~ "tag: 6.0.0"
      assert content["docs/basics.md"]
    end

    test "a chart from a helm repository gets its post-render overlay from the service's repository" do
      # the user's setup: values files and a kustomize-postrender folder in git, the chart from a helm repository.
      # Only the values files used to be spliced in, so the agent failed with "error preparing kustomize overlay:
      # lstat .../kustomize-postrender: no such file or directory"
      svc = helm_repo_service(%{values_files: ["values-qualys.yaml"], kustomize_postrender: "kustomize-postrender"})
      stub_fetches(svc)

      content = tarstream!(svc)

      assert content["Chart.yaml"] =~ "qualys"
      assert content["values-qualys.yaml"] == "replicas: 2"
      assert content["kustomize-postrender/kustomization.yaml"] =~ "patches"
      assert content["kustomize-postrender/patches/tolerations.yaml"]
      refute content["unrelated/README.md"]
      refute content["kustomize-postrender-old/kustomization.yaml"], "only the named folder, not one sharing its prefix"
    end

    test "a post-render overlay is spliced in without values files too" do
      svc = helm_repo_service(%{kustomize_postrender: "./kustomize-postrender/", values: "image: x"})
      stub_fetches(svc)

      content = tarstream!(svc)

      assert content["Chart.yaml"] =~ "qualys"
      assert content["kustomize-postrender/kustomization.yaml"]
      assert content["values.yaml.static"] == "image: x"
      refute content["values-qualys.yaml"]
    end

    test "lua files and folders from the service's repository are spliced in with a chart from a helm repository" do
      svc = helm_repo_service(%{lua_file: "lua/values.lua", lua_folder: "lua/lib"})
      stub_fetches(svc)

      content = tarstream!(svc)

      assert content["lua/values.lua"] == "return {}"
      assert content["lua/lib/util.lua"] == "return 1"
      refute content["kustomize-postrender/kustomization.yaml"]
    end

    test "git_paths/2 names folders however they're written" do
      contents = Map.new(git_contents())
      helm = fn attrs -> struct(Console.Schema.Service.Helm, attrs) end

      for kp <- ["kustomize-postrender", "kustomize-postrender/", "./kustomize-postrender", " ./kustomize-postrender/ "] do
        assert Services.git_paths(contents, helm.(kustomize_postrender: kp)) |> Map.keys() |> Enum.sort() ==
                 ["kustomize-postrender/kustomization.yaml", "kustomize-postrender/patches/tolerations.yaml"]
      end

      assert map_size(Services.git_paths(contents, helm.(kustomize_postrender: "."))) == map_size(contents)
      assert Services.git_paths(contents, helm.(kustomize_postrender: "")) == %{}
      assert Services.git_paths(contents, helm.([])) == %{}
    end

    @tag :skip
    test "it can support dod repos" do
      git = insert(:git_repository, url: "https://repo1.dso.mil/big-bang/bigbang.git")
      git2 = insert(:git_repository, url: "https://github.com/pluralsh/deployment-operator.git")

      svc = insert(:service,
        repository: git2,
        git: %{ref: "main", folder: "charts/deployment-operator"},
        helm: %{
          repository_id: git.id,
          git: %{ref: "refs/tags/3.2.0", folder: "chart"},
          values_files: ["values.yaml.liquid"]
        }
      )

      {:ok, f} = Services.tarstream(svc)
      {:ok, content} = Tar.tar_stream(f)
      content = Map.new(content)

      assert content["Chart.yaml"] =~ "bigbang"
      assert content["templates/istiod/values.yaml"]
      assert content["values.yaml.liquid"]
    end
  end

  describe "#digest/1 with a post-render overlay" do
    test "it changes when the overlay's repository does, for a chart from a helm repository" do
      svc = helm_repo_service(%{kustomize_postrender: "kustomize-postrender"})
      expect(Console.Deployments.Helm.Discovery, :digest, 2, fn _, _, _ -> {:ok, "chart-sha"} end)
      expect(Console.Deployments.Git.Discovery, :digest, fn _, _ -> {:ok, "git-sha-1"} end)
      {:ok, before} = Services.digest(svc)

      expect(Console.Deployments.Git.Discovery, :digest, fn _, _ -> {:ok, "git-sha-2"} end)
      {:ok, aft} = Services.digest(svc)

      assert before != aft
    end
  end

  defp helm_repo_service(helm_attrs) do
    git = insert(:git_repository, url: "https://github.com/acme/infra.git")
    insert(:service,
      repository: git,
      git: %{ref: "main", folder: "services/qualys"},
      helm: Map.merge(%{url: "https://charts.example.com", chart: "qualys", version: "1.0.0"}, helm_attrs)
    )
  end

  defp git_contents() do
    [
      {"values-qualys.yaml", "replicas: 2"},
      {"kustomize-postrender/kustomization.yaml", "patches:\n- path: patches/tolerations.yaml\n"},
      {"kustomize-postrender/patches/tolerations.yaml", "kind: DaemonSet\n"},
      {"kustomize-postrender-old/kustomization.yaml", "patches: []\n"},
      {"lua/values.lua", "return {}"},
      {"lua/lib/util.lua", "return 1"},
      {"unrelated/README.md", "# infra"}
    ]
  end

  # the service's repository and the chart, without fetching either
  defp stub_fetches(svc) do
    {:ok, repo} = Tar.tarball(git_contents())
    {:ok, chart} = Tar.tarball([{"Chart.yaml", "name: qualys\nversion: 1.0.0\n"}, {"values.yaml", "replicas: 1"}])
    expect(Console.Deployments.Git.Discovery, :fetch, fn %{id: id} when id == svc.id -> {:ok, repo} end)
    expect(Console.Deployments.Helm.Discovery, :fetch, fn "https://charts.example.com", "qualys", "1.0.0" -> {:ok, chart, "chart-sha"} end)
  end

  defp tarstream!(svc) do
    {:ok, f} = Services.tarstream(svc)
    {:ok, content} = Tar.tar_stream(f)
    Map.new(content)
  end

  describe "#digest/1" do
    test "it can fetch a chart for a helm service" do
      svc = insert(:service,
        helm: %{chart: "podinfo", version: "5.0", repository: %{name: "podinfo", namespace: "helm-charts"}}
      )
      name = Console.Deployments.Helm.Charts.chart_name("podinfo", "podinfo", "5.0")
      expect(Kube.Client, :get_helm_chart, 2, fn "helm-charts", ^name -> {:ok, %Kube.HelmChart{
        spec: %Kube.HelmChart.Spec{chart: "podinfo"},
        status: %Kube.HelmChart.Status{
          artifact: %Kube.HelmChart.Status.Artifact{digest: "sha", url: "https://stefanprodan.github.io/podinfo/podinfo-6.5.3.tgz"}
        }
      }} end)

      {:ok, sha} = Services.digest(svc)
      {:ok, ^sha} = Services.digest(svc)
    end

    test "it can fetch a chart for a helm service by url" do
      svc = insert(:service,
        helm: %{
          url: "https://stefanprodan.github.io/podinfo",
          chart: "podinfo",
          version: "6.5.2"
        }
      )

      {:ok, sha} = Services.digest(svc)
      {:ok, ^sha} = Services.digest(svc)
    end

    test "a native helm url takes priority over a flux helm repository" do
      svc = insert(:service,
        helm: %{
          url: "https://stefanprodan.github.io/podinfo",
          chart: "podinfo",
          version: "6.5.2",
          repository: %{name: "podinfo", namespace: "helm-charts"}
        }
      )

      expect(Console.Deployments.Helm.Discovery, :digest, 2, fn "https://stefanprodan.github.io/podinfo", "podinfo", "6.5.2" ->
        {:ok, "chart-sha"}
      end)
      reject(&Kube.Client.get_helm_chart/2)
      reject(&Kube.Client.create_helm_chart/2)

      {:error, _} = Console.Deployments.Helm.Charts.get(svc)
      {:ok, sha} = Services.digest(svc)
      {:ok, ^sha} = Services.digest(svc)
    end

    test "it can splice in a new values.yaml.static" do
      git = insert(:git_repository, url: "https://github.com/pluralsh/deployment-operator.git")
      svc = insert(:service, helm: %{values: "value: test"}, repository: git, git: %{ref: "main", folder: "charts/deployment-operator"})

      {:ok, sha} = Services.digest(svc)
      {:ok, ^sha} = Services.digest(svc)
    end

    test "it can support multiple sources" do
      git = insert(:git_repository, url: "https://github.com/pluralsh/console.git")
      svc = insert(:service,
        repository: git,
        git: %{ref: "master", folder: "test-apps/helm-values"},
        helm: %{
          chart: "podinfo",
          version: "5.0",
          repository: %{name: "podinfo", namespace: "helm-charts"},
          values_files: ["values-podinfo.yaml"]
        }
      )

      name = Console.Deployments.Helm.Charts.chart_name("podinfo", "podinfo", "5.0")
      expect(Kube.Client, :get_helm_chart, 2, fn "helm-charts", ^name -> {:ok, %Kube.HelmChart{
        spec: %Kube.HelmChart.Spec{chart: "podinfo"},
        status: %Kube.HelmChart.Status{
          artifact: %Kube.HelmChart.Status.Artifact{digest: "sha", url: "https://stefanprodan.github.io/podinfo/podinfo-6.5.3.tgz"}
        }
      }} end)

      {:ok, sha} = Services.digest(svc)
      {:ok, ^sha} = Services.digest(svc)
    end

    test "digest changes when helm lua paths change on a git-backed service" do
      git = insert(:git_repository, url: "https://github.com/pluralsh/deployment-operator.git")
      cluster = insert(:cluster)
      user = admin_user()

      {:ok, svc} =
        Services.create_service(
          %{
            name: "lua-digest-service",
            namespace: "default",
            version: "0.0.1",
            repository_id: git.id,
            git: %{ref: "main", folder: "charts/deployment-operator"},
            helm: %{lua_folder: "lua", values: "x: 1"}
          },
          cluster.id,
          user
        )

      {:ok, folder_sha} = Services.digest(svc)

      {:ok, updated} =
        Services.update_service(
          %{helm: %{lua_folder: "scripts/lua", values: "x: 1"}},
          svc.id,
          user
        )

      assert updated.helm.lua_folder == "scripts/lua"

      {:ok, other_sha} = Services.digest(updated)
      refute folder_sha == other_sha
    end

    test "digest resolves git when helm url and lua folder are both configured" do
      git = insert(:git_repository, url: "https://github.com/pluralsh/deployment-operator.git")
      cluster = insert(:cluster)
      user = admin_user()

      {:ok, svc} =
        Services.create_service(
          %{
            name: "lua-url-digest-service",
            namespace: "default",
            version: "0.0.1",
            repository_id: git.id,
            git: %{ref: "main", folder: "charts/deployment-operator"},
            helm: %{
              url: "https://stefanprodan.github.io/podinfo",
              chart: "podinfo",
              version: "6.5.2",
              lua_folder: "lua"
            }
          },
          cluster.id,
          user
        )

      {:ok, sha} = Services.digest(svc)

      {:ok, updated} =
        Services.update_service(
          %{helm: %{lua_folder: "scripts/lua"}},
          svc.id,
          user
        )

      assert {:ok, other_sha} = Services.digest(updated)
      refute sha == other_sha
    end
  end
end
