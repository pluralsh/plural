defmodule Console.GraphQl.Deployments.ServiceQueriesTest do
  use Console.DataCase, async: true
  use Mimic
  alias Console.Deployments.Clusters

  describe "serviceDeployments" do
    test "it can list services in the system" do
      cluster = insert(:cluster)
      services = insert_list(3, :service, cluster: cluster)

      {:ok, %{data: %{"serviceDeployments" => found}}} = run_query("""
        query Services($clusterId: ID!) {
          serviceDeployments(clusterId: $clusterId, first: 5) {
            edges { node { id name } }
          }
        }
      """, %{"clusterId" => cluster.id}, %{current_user: admin_user()})

      found = from_connection(found)

      assert ids_equal(found, services)
      assert Enum.all?(found, & &1["name"])
    end

    test "it can list services by project" do
      project = insert(:project)
      insert_list(3, :service)
      services = for _ <- 1..3,
        do: insert(:service, cluster: insert(:cluster, project: project))

      {:ok, %{data: %{"serviceDeployments" => found}}} = run_query("""
        query Services($projectId: ID!) {
          serviceDeployments(projectId: $projectId, first: 5) {
            edges { node { id name } }
          }
        }
      """, %{"projectId" => project.id}, %{current_user: admin_user()})

      found = from_connection(found)

      assert ids_equal(found, services)
      assert Enum.all?(found, & &1["name"])
    end

    test "it can sideload helm repositories" do
      cluster = insert(:cluster)
      services = insert_list(3, :service, cluster: cluster)
      svc = insert(:service, cluster: cluster, helm: %{chart: "chart", version: "0.1.0", repository: %{namespace: "ns", name: "name"}})
      expect(Console.Deployments.Git, :cached_helm_repositories, fn ->
        {:ok, [%Kube.HelmRepository{
          metadata: %{namespace: "ns", name: "name"},
          spec: %Kube.HelmRepository.Spec{url: "https://helm.sh"},
        }]}
      end)

      {:ok, %{data: %{"serviceDeployments" => found}}} = run_query("""
        query Services($clusterId: ID!) {
          serviceDeployments(clusterId: $clusterId, first: 5) {
            edges { node {
                id
                helmRepository { spec { url } }
            } }
          }
        }
      """, %{"clusterId" => cluster.id}, %{current_user: admin_user()})

      found = from_connection(found)

      assert ids_equal(found, [svc | services])
      assert Enum.any?(found, & &1["helmRepository"])
    end

    test "it can list services in the system by cluster handle" do
      cluster = insert(:cluster, handle: "test")
      services = insert_list(3, :service, cluster: cluster)
      insert_list(3, :service)

      {:ok, %{data: %{"serviceDeployments" => found}}} = run_query("""
        query Services($cluster: String!) {
          serviceDeployments(cluster: $cluster, first: 5) {
            edges { node { id name } }
          }
        }
      """, %{"cluster" => cluster.handle}, %{current_user: admin_user()})

      found = from_connection(found)

      assert ids_equal(found, services)
      assert Enum.all?(found, & &1["name"])
    end

    test "it will respect rbac" do
      user = insert(:user)
      %{group: group} = insert(:group_member, user: user)
      cluster = insert(:cluster, write_bindings: [%{group_id: group.id}])
      svcs  = insert_list(3, :service, cluster: cluster)
      other = insert(:service, read_bindings: [%{user_id: user.id}])
      insert_list(3, :service)

      {:ok, %{data: %{"serviceDeployments" => found}}} = run_query("""
        query {
          serviceDeployments(first: 10) { edges { node { id } } }
        }
      """, %{}, %{current_user: user})

      assert from_connection(found)
             |> ids_equal([other | svcs])

      {:ok, %{data: %{"serviceDeployments" => found}}} = run_query("""
        query {
          serviceDeployments(first: 10) { edges { node { id } } }
        }
      """, %{}, %{current_user: insert(:user)})

      assert from_connection(found) == []
    end
  end

  describe "serviceTree" do
    test "it can list services in the system" do
      cluster = insert(:cluster)
      services = insert_list(3, :service, cluster: cluster)
      depth_1 = for s <- services, do: insert(:service, parent: s)
      depth_2 = for s <- depth_1, do: insert(:service, parent: s)
      insert_list(3, :service)

      {:ok, %{data: %{"serviceTree" => found}}} = run_query("""
        query Services($clusterId: ID!) {
          serviceTree(clusterId: $clusterId, first: 20) {
            edges { node { id name } }
          }
        }
      """, %{"clusterId" => cluster.id}, %{current_user: admin_user()})

      found = from_connection(found)

      assert ids_equal(found, services ++ depth_1 ++ depth_2)
      assert Enum.all?(found, & &1["name"])
    end
  end


  describe "serviceDeployment" do
    test "it can fetch a services configuration and revisions" do
      user = admin_user()
      cluster = insert(:cluster)
      repository = insert(:git_repository)
      {:ok, service} = create_service(cluster, user, [
        name: "test",
        namespace: "test",
        git: %{ref: "master", folder: "k8s"},
        repository_id: repository.id,
        configuration: [%{name: "name", value: "value"}]
      ])
      components = insert_list(3, :service_component, service: service)

      {:ok, %{data: %{"serviceDeployment" => found}}} = run_query("""
        query Service($id: ID!) {
          serviceDeployment(id: $id) {
            name
            namespace
            git { ref folder }
            repository { id }
            configuration { name value }
            revisions(first: 5) { edges { node { id } } }
            components { id group synced state}
          }
        }
      """, %{"id" => service.id}, %{current_user: user})

      assert found["name"] == "test"
      assert found["namespace"] == "test"
      assert found["git"]["ref"] == "master"
      assert found["git"]["folder"] == "k8s"
      [conf] = found["configuration"]
      assert conf["name"] == "name"
      assert conf["value"] == "value"

      [revision] = from_connection(found["revisions"])
      assert revision["id"] == service.revision_id

      assert ids_equal(found["components"], components)
      assert Enum.all?(found["components"], & &1["synced"])
      assert Enum.all?(found["components"], & &1["group"] == "networking.k8s.io")
      assert Enum.all?(found["components"], & &1["state"] == "RUNNING")
    end

    test "it can allow permissions to be propagated from projects" do
      user = insert(:user, service_account: true)
      project = insert(:project, write_bindings: [%{user_id: user.id}])
      cluster = insert(:cluster, project: project)
      repository = insert(:git_repository)
      {:ok, service} = create_service(cluster, user, [
        name: "test",
        namespace: "test",
        git: %{ref: "master", folder: "k8s"},
        repository_id: repository.id,
        configuration: [%{name: "name", value: "value"}]
      ])

      {:ok, %{data: %{"serviceDeployment" => found}}} = run_query("""
        query Service($cluster: String!, $name: String!) {
          serviceDeployment(cluster: $cluster, name: $name) {
            name
            namespace
            git { ref folder }
            repository { id }
          }
        }
      """, %{"cluster" => service.cluster_id, "name" => service.name}, %{current_user: user})

      assert found["name"] == "test"
      assert found["namespace"] == "test"
      assert found["git"]["ref"] == "master"
      assert found["git"]["folder"] == "k8s"
    end

    test "it can fetch a service by handle/name" do
      user = admin_user()
      cluster = insert(:cluster, handle: "test")
      repository = insert(:git_repository)
      {:ok, service} = create_service(cluster, user, [
        name: "test",
        namespace: "test",
        git: %{ref: "master", folder: "k8s"},
        repository_id: repository.id,
        configuration: [%{name: "name", value: "value"}]
      ])

      {:ok, %{data: %{"serviceDeployment" => found}}} = run_query("""
        query Service($cluster: String!, $name: String!) {
          serviceDeployment(cluster: $cluster, name: $name) {
            id
            name
            namespace
          }
        }
      """, %{"cluster" => "test", "name" => "test"}, %{current_user: user})

      assert found["id"] == service.id
      assert found["name"] == "test"
      assert found["namespace"] == "test"
    end

    test "it can fetch alerts for a service" do
      user = admin_user()
      cluster = insert(:cluster, handle: "test")
      repository = insert(:git_repository)
      {:ok, service} = create_service(cluster, user, [
        name: "test",
        namespace: "test",
        git: %{ref: "master", folder: "k8s"},
        repository_id: repository.id,
        configuration: [%{name: "name", value: "value"}]
      ])

      alerts = insert_list(3, :alert, service: service)

      {:ok, %{data: %{"serviceDeployment" => found}}} = run_query("""
        query Service($cluster: String!, $name: String!) {
          serviceDeployment(cluster: $cluster, name: $name) {
            id
            name
            namespace
            alerts(first: 5) { edges { node { id } } }
          }
        }
      """, %{"cluster" => "test", "name" => "test"}, %{current_user: user})

      assert found["id"] == service.id
      assert found["name"] == "test"
      assert found["namespace"] == "test"
      assert from_connection(found["alerts"])
             |> ids_equal(alerts)
    end

    test "clusters can fetch a services configuration and revisions" do
      user = admin_user()
      cluster = insert(:cluster)
      repository = insert(:git_repository)
      {:ok, service} = create_service(cluster, user, [
        name: "test",
        namespace: "test",
        git: %{ref: "master", folder: "k8s"},
        repository_id: repository.id,
        configuration: [%{name: "name", value: "value"}]
      ])
      components = insert_list(3, :service_component, service: service)

      {:ok, %{data: %{"serviceDeployment" => found}}} = run_query("""
        query Service($id: ID!) {
          serviceDeployment(id: $id) {
            name
            namespace
            git { ref folder }
            repository { id }
            configuration { name value }
            revisions(first: 5) { edges { node { id } } }
            components { id group synced state}
          }
        }
      """, %{"id" => service.id}, %{cluster: cluster})

      assert found["name"] == "test"
      assert found["namespace"] == "test"
      assert found["git"]["ref"] == "master"
      assert found["git"]["folder"] == "k8s"
      [conf] = found["configuration"]
      assert conf["name"] == "name"
      assert conf["value"] == "value"

      [revision] = from_connection(found["revisions"])
      assert revision["id"] == service.revision_id

      assert ids_equal(found["components"], components)
      assert Enum.all?(found["components"], & &1["synced"])
      assert Enum.all?(found["components"], & &1["group"] == "networking.k8s.io")
      assert Enum.all?(found["components"], & &1["state"] == "RUNNING")
    end

    test "it can fetch helm values with rbac protection" do
      user = admin_user()
      reader = insert(:user)
      cluster = insert(:cluster)
      repository = insert(:git_repository)
      {:ok, service} = create_service(cluster, user, [
        name: "test",
        namespace: "test",
        git: %{ref: "master", folder: "k8s"},
        helm: %{values: "secret: value"},
        repository_id: repository.id,
        configuration: [%{name: "name", value: "value"}],
        read_bindings: [%{user_id: reader.id}]
      ])

      {:ok, %{data: %{"serviceDeployment" => found}}} = run_query("""
        query Service($id: ID!) {
          serviceDeployment(id: $id) {
            name
            namespace
            git { ref folder }
            helm { values }
            repository { id }
          }
        }
      """, %{"id" => service.id}, %{current_user: user})

      assert found["helm"]["values"] == "secret: value"

      {:ok, %{data: %{"serviceDeployment" => found}, errors: [_ | _]}} = run_query("""
        query Service($id: ID!) {
          serviceDeployment(id: $id) {
            name
            namespace
            git { ref folder }
            helm { values }
            repository { id }
          }
        }
      """, %{"id" => service.id}, %{current_user: reader})

      refute found["helm"]["values"]
    end

    test "it can fetch service component node metrics" do
      user = admin_user()
      service = insert(:service)
      component = insert(:service_component,
        service: service,
        group: "apps",
        version: "v1",
        kind: "Deployment",
        namespace: "ns",
        name: "name"
      )
      deployment_settings(prometheus_connection: %{url: "example.com"})

      expect(Req, :post, 12, fn _, opts ->
        [{"query", query} | _] = opts[:form]
        value =
          cond do
            String.contains?(query, "container_cpu_usage_seconds_total") and String.contains?(query, "by (pod)") ->
              "pod-cpu"
            String.contains?(query, "container_memory_working_set_bytes") and String.contains?(query, "by (pod)") ->
              "pod-mem"
            String.contains?(query, "container_cpu_usage_seconds_total") ->
              "cpu"
            String.contains?(query, "container_memory_working_set_bytes") ->
              "mem"
            String.contains?(query, "resource_requests{resource=\"cpu\"") and String.contains?(query, "by (pod)") ->
              "pod-cpu-requests"
            String.contains?(query, "resource_requests{resource=\"memory\"") and String.contains?(query, "by (pod)") ->
              "pod-mem-requests"
            String.contains?(query, "resource_limits{resource=\"cpu\"") and String.contains?(query, "by (pod)") ->
              "pod-cpu-limits"
            String.contains?(query, "resource_limits{resource=\"memory\"") and String.contains?(query, "by (pod)") ->
              "pod-mem-limits"
            String.contains?(query, "resource_requests{resource=\"cpu\"") ->
              "cpu-requests"
            String.contains?(query, "resource_requests{resource=\"memory\"") ->
              "mem-requests"
            String.contains?(query, "resource_limits{resource=\"cpu\"") ->
              "cpu-limits"
            String.contains?(query, "resource_limits{resource=\"memory\"") ->
              "mem-limits"
            true ->
              "unknown"
          end

        {:ok, %Req.Response{status: 200, body: Poison.encode!(%{data: %{result: [
          %{values: [[1, value]]}
        ]}})}}
      end)


      {:ok, %{data: %{"serviceDeployment" => found}}} = run_query("""
        query serviceDeployment($id: ID!, $componentId: ID!) {
          serviceDeployment(id: $id) {
            id
            componentMetrics(componentId: $componentId) {
              cpu { values { timestamp value } }
              mem { values { timestamp value } }
              podCpu { values { timestamp value } }
              podMem { values { timestamp value } }
              cpuRequests { values { timestamp value } }
              memRequests { values { timestamp value } }
              cpuLimits { values { timestamp value } }
              memLimits { values { timestamp value } }
              podCpuRequests { values { timestamp value } }
              podMemRequests { values { timestamp value } }
              podCpuLimits { values { timestamp value } }
              podMemLimits { values { timestamp value } }
            }
          }
        }
      """, %{"id" => service.id, "componentId" => component.id}, %{current_user: user})

      assert found["id"] == service.id
      metrics = found["componentMetrics"]
      assert hd(hd(metrics["cpu"])["values"])["value"] == "cpu"
      assert hd(hd(metrics["mem"])["values"])["value"] == "mem"
      assert hd(hd(metrics["podCpu"])["values"])["value"] == "pod-cpu"
      assert hd(hd(metrics["podMem"])["values"])["value"] == "pod-mem"
      assert hd(hd(metrics["cpuRequests"])["values"])["value"] == "cpu-requests"
      assert hd(hd(metrics["memRequests"])["values"])["value"] == "mem-requests"
      assert hd(hd(metrics["cpuLimits"])["values"])["value"] == "cpu-limits"
      assert hd(hd(metrics["memLimits"])["values"])["value"] == "mem-limits"
      assert hd(hd(metrics["podCpuRequests"])["values"])["value"] == "pod-cpu-requests"
      assert hd(hd(metrics["podMemRequests"])["values"])["value"] == "pod-mem-requests"
      assert hd(hd(metrics["podCpuLimits"])["values"])["value"] == "pod-cpu-limits"
      assert hd(hd(metrics["podMemLimits"])["values"])["value"] == "pod-mem-limits"
    end

    test "it only runs the selected service usage queries, grouped by pod" do
      user = admin_user()
      service = insert(:service, namespace: "ns")
      deployment_settings(prometheus_connection: %{url: "example.com"})

      expect(Req, :post, 3, fn _, opts ->
        [{"query", query} | _] = opts[:form]
        assert query =~ ~s|cluster="#{service.cluster.handle}",namespace="ns"|
        label = if query =~ "kubelet_volume_stats", do: "persistentvolumeclaim", else: "pod"
        assert query =~ "by (#{label}) ("

        {:ok, %Req.Response{status: 200, body: Poison.encode!(%{data: %{result: [
          %{metric: %{label => "x"}, values: [[1, "1"]]}
        ]}})}}
      end)

      {:ok, %{data: %{"serviceDeployment" => found}}} = run_query("""
        query serviceDeployment($id: ID!) {
          serviceDeployment(id: $id) {
            serviceUsageMetrics(groupBy: POD) {
              __typename
              cpuThrottling { metric values { timestamp value } }
              networkReceive { metric values { timestamp value } }
              volumeFullness { metric values { timestamp value } }
            }
          }
        }
      """, %{"id" => service.id}, %{current_user: user})

      metrics = found["serviceUsageMetrics"]
      assert hd(metrics["cpuThrottling"])["metric"]["pod"] == "x"
      assert hd(metrics["networkReceive"])["metric"]["pod"] == "x"
      assert hd(metrics["volumeFullness"])["metric"]["persistentvolumeclaim"] == "x"
    end

    test "it can fetch a service heat map" do
      user = admin_user()
      service = insert(:service)
      deployment_settings(prometheus_connection: %{url: "example.com"})

      expect(Req, :post, 2, fn _, _ ->
        {:ok, %Req.Response{status: 200, body: Poison.encode!(%{data: %{result: [
          %{value: [1, "1"]}
        ]}})}}
      end)

      {:ok, %{data: %{"serviceDeployment" => found}}} = run_query("""
        query serviceDeployment($id: ID!) {
          serviceDeployment(id: $id) {
            id
            heatMap {
              cpu { value { timestamp value } }
              memory { value { timestamp value } }
            }
          }
        }
      """, %{"id" => service.id}, %{current_user: user})

      assert found["id"] == service.id
      refute Enum.empty?(found["heatMap"]["cpu"])
      refute Enum.empty?(found["heatMap"]["memory"])
    end

    test "it can fetch a raw resource by component id" do
      user = insert(:user)
      cluster = insert(:cluster, self: true)
      svc = insert(:service, cluster: cluster, read_bindings: [%{user_id: user.id}])
      component = insert(:service_component, group: nil, namespace: nil, service: svc, kind: "Namespace", name: "test", version: "v1")
      expect(Clusters, :api_discovery, fn _ -> %{} end)
      expect(Clusters, :control_plane, fn _ -> %Kazan.Server{} end)
      expect(Kube.Utils, :run, fn
        %{path: "/api/v1/namespaces/test"} ->
          {:ok, %{"apiVersion" => "v1", "kind" => "Namespace", "metadata" => %{"name" => "test"}}}
      end)

      {:ok, %{data: %{"serviceDeployment" => found}}} = run_query("""
        query serviceDeployment($id: ID!, $componentId: ID) {
          serviceDeployment(id: $id) {
            id
            rawResource(componentId: $componentId) {
              raw
            }
          }
        }
      """, %{"id" => svc.id, "componentId" => component.id}, %{current_user: user})

      assert found["id"] == svc.id
      assert found["rawResource"]["raw"]
    end

    test "it can fetch a raw resource by component child id" do
      user = insert(:user)
      cluster = insert(:cluster, self: true)
      svc = insert(:service, cluster: cluster, read_bindings: [%{user_id: user.id}])
      component = insert(:service_component, group: nil, namespace: nil, service: svc, kind: "Namespace", name: "test", version: "v1")
      child = insert(:service_component_child, group: nil, namespace: nil, component: component, kind: "Namespace", name: "test", version: "v1")
      expect(Clusters, :api_discovery, fn _ -> %{} end)
      expect(Clusters, :control_plane, fn _ -> %Kazan.Server{} end)
      expect(Kube.Utils, :run, fn
        %{path: "/api/v1/namespaces/test"} ->
          {:ok, %{"apiVersion" => "v1", "kind" => "Namespace", "metadata" => %{"name" => "test"}}}
      end)

      {:ok, %{data: %{"serviceDeployment" => found}}} = run_query("""
        query serviceDeployment($id: ID!, $componentId: ID, $childId: ID) {
          serviceDeployment(id: $id) {
            id
            rawResource(componentId: $componentId, childId: $childId) {
              raw
            }
          }
        }
      """, %{"id" => svc.id, "childId" => child.id}, %{current_user: user})

      assert found["id"] == svc.id
      assert found["rawResource"]["raw"]
    end

    test "it respects rbac" do
      user = insert(:user)
      service = insert(:service, read_bindings: [%{user_id: user.id}])

      {:ok, %{data: %{"serviceDeployment" => found}}} = run_query("""
        query serviceDeployment($id: ID!) {
          serviceDeployment(id: $id) {
            id
            editable
          }
        }
      """, %{"id" => service.id}, %{current_user: user})

      assert found["id"] == service.id
      refute found["editable"]

      {:ok, %{errors: [_ | _]}} = run_query("""
        query serviceDeployment($id: ID!) {
          serviceDeployment(id: $id) { id }
        }
      """, %{"id" => service.id}, %{current_user: insert(:user)})
    end

    test "it can sideload logs for a service" do
      user = insert(:user)
      service = insert(:service, read_bindings: [%{user_id: user.id}])
      deployment_settings(loki_connection: %{host: "https://loki", user: "user", password: "pwd"})

      expect(Req, :get, fn _, _ ->
        {:ok, %Req.Response{status: 200, body: Poison.encode!(%{data: %{result: [
          %{stream: %{"var" => "val"}, values: [["1", "hello"]]},
          %{stream: %{"var" => "val2"}, values: [["1", "world"]]}
        ]}}
      )}}
      end)

      {:ok, %{data: %{"serviceDeployment" => found}}} = run_query("""
        query serviceDeployment($id: ID!, $loki: LokiQuery!) {
          serviceDeployment(id: $id) {
            id
            logs(query: $loki, limit: 50) {
              values { timestamp value }
            }
          }
        }
      """, %{"id" => service.id, "loki" => %{"labels" => [], "filter" => %{"text" => "something"}}}, %{current_user: user})

      assert Enum.flat_map(found["logs"], &Enum.map(&1["values"], fn v -> v["value"] end)) == ["hello", "world"]
    end
  end

  describe "clusterServices" do
    test "it can fetch the services for a cluster" do
      cluster = insert(:cluster)
      services = insert_list(3, :service, cluster: cluster)
      insert_list(3, :service)

      {:ok, %{data: %{"clusterServices" => svcs}}} = run_query("""
        query {
          clusterServices { id tarball }
        }
      """, %{}, %{cluster: cluster})

      assert ids_equal(svcs, services)
      assert Enum.all?(svcs, & &1["tarball"])
    end
  end

  describe "pagedClusterServices" do
    test "it can fetch the services for a cluster" do
      cluster = insert(:cluster)
      services = insert_list(3, :service, cluster: cluster)
      insert_list(3, :service)

      {:ok, %{data: %{"pagedClusterServices" => found}}} = run_query("""
        query {
          pagedClusterServices(first: 5) {
            edges {
              node { id tarball }
            }
          }
        }
      """, %{}, %{cluster: cluster})

      svcs = from_connection(found)
      assert ids_equal(svcs, services)
      assert Enum.all?(svcs, & &1["tarball"])
    end
  end

  describe "serviceStatuses" do
    test "it can list the statuses counts for a service query" do
      cluster = insert(:cluster)
      insert_list(3, :service, cluster: cluster, status: :stale)
      insert_list(2, :service, cluster: cluster, status: :healthy)

      {:ok, %{data: %{"serviceStatuses" => statuses}}} = run_query("""
        query statuses($cluster: ID!) {
          serviceStatuses(clusterId: $cluster) { status count }
        }
      """, %{"cluster" => cluster.id}, %{current_user: admin_user()})

      statuses = Map.new(statuses, & {&1["status"], &1["count"]})
      assert statuses["STALE"] == 3
      assert statuses["HEALTHY"] == 2
    end
  end

  describe "globalServices" do
    test "it can list global services in the system" do
      globals = insert_list(3, :global_service)

      {:ok, %{data: %{"globalServices" => found}}} = run_query("""
        query {
          globalServices(first: 5) {
            edges { node { id } }
          }
        }
      """, %{}, %{current_user: admin_user()})

      assert from_connection(found)
             |> ids_equal(globals)
    end
  end

  describe "secrets read through a service" do
    setup do
      user = insert(:user)
      cluster = insert(:cluster)
      service = insert(:service, cluster: cluster, read_bindings: [%{user_id: user.id}])
      stack = insert(:stack)
      Console.Repo.insert!(%Console.Schema.StackOutput{stack_id: stack.id, name: "public", value: "public-value", secret: false})
      Console.Repo.insert!(%Console.Schema.StackOutput{stack_id: stack.id, name: "private", value: "hidden-output", secret: true})
      context = insert(:service_context, secrets: [%{name: "key", value: "hidden-secret"}])
      Console.Repo.insert!(%Console.Schema.ServiceContextBinding{service_id: service.id, context_id: context.id})
      Console.Repo.insert!(%Console.Schema.ServiceImport{service_id: service.id, stack_id: stack.id})

      [user: user, cluster: cluster, service: service, stack: stack]
    end

    @through_service """
      query Service($id: ID!) {
        serviceDeployment(id: $id) {
          contexts { name secrets { name value } }
          imports { outputs { name value } }
        }
      }
    """

    test "readers get everything but the secrets", %{user: user, service: service} do
      {:ok, %{data: %{"serviceDeployment" => found}}} = run_query(@through_service, %{"id" => service.id}, %{current_user: user})

      assert [%{"secrets" => []}] = found["contexts"]
      assert [%{"outputs" => [%{"name" => "public", "value" => "public-value"}]}] = found["imports"]
    end

    test "writers and the service's own cluster get them", %{cluster: cluster, service: service} do
      for ctx <- [%{current_user: admin_user()}, %{cluster: cluster}] do
        {:ok, %{data: %{"serviceDeployment" => found}}} = run_query(@through_service, %{"id" => service.id}, ctx)

        assert [%{"secrets" => [%{"name" => "key", "value" => "hidden-secret"}]}] = found["contexts"]
        assert [%{"outputs" => outputs}] = found["imports"]
        assert Enum.any?(outputs, & &1["value"] == "hidden-output")
      end
    end
  end

  describe "the agent's service queries" do
    @agent_queries "go/client/generated/persisted-queries/queries.json"
                   |> File.read!()
                   |> Jason.decode!()
                   |> Map.get("operations")
                   |> Map.values()

    test "the number of database queries doesn't grow with the services, contexts or imports of a cluster" do
      query = Enum.find(@agent_queries, & &1 =~ "query PagedClusterServicesForAgent")
      [few, many] = for size <- [2, 10] do
        cluster = insert(:cluster)
        for _ <- 1..size, do: agent_service(cluster, size)

        {found, queries} = track_queries(fn ->
          {:ok, %{data: %{"pagedClusterServices" => found}} = res} = run_query(query, %{"first" => 100}, %{cluster: cluster})
          refute res[:errors]
          from_connection(found)
        end)

        assert length(found) == size
        for svc <- found do
          assert length(svc["contexts"]) == size
          assert length(svc["imports"]) == size
          assert Enum.all?(svc["imports"], & [%{"value" => "hidden-output", "secret" => true}] = &1["outputs"])
        end

        length(queries)
      end

      assert few > 0
      assert many == few
    end

    defp agent_service(cluster, size) do
      service = insert(:service, cluster: cluster)
      for _ <- 1..size do
        context = insert(:service_context, secrets: [%{name: "key", value: "hidden-secret"}])
        Console.Repo.insert!(%Console.Schema.ServiceContextBinding{service_id: service.id, context_id: context.id})
        stack = insert(:stack)
        Console.Repo.insert!(%Console.Schema.StackOutput{stack_id: stack.id, name: "private", value: "hidden-output", secret: true})
        Console.Repo.insert!(%Console.Schema.ServiceImport{service_id: service.id, stack_id: stack.id})
      end
    end
  end

  describe "requestManifests" do
    test "admins can request manifests" do
      service = insert(:service)

      {:ok, %{data: %{"requestManifests" => found}}} = run_query("""
        query Request($id: ID!) {
          requestManifests(id: $id) { id }
        }
      """, %{"id" => service.id}, %{current_user: admin_user()})


      assert found["id"] == service.id
    end

    test "non-admins cannot request manifests" do
      service = insert(:service)

      {:ok, %{errors: [_ | _]}} = run_query("""
        query Request($id: ID!) {
          requestManifests(id: $id) { id }
        }
      """, %{"id" => service.id}, %{current_user: insert(:user)})
    end
  end

  describe "fetchManifests" do
    @tag :skip
    test "admins can fetch manifests" do
      service = insert(:service)
      Console.Deployments.Services.save_manifests(["testing"], service.id, service.cluster)

      {:ok, %{data: %{"fetchManifests" => ["testing"]}}} = run_query("""
        query Fetch($id: ID!) {
          fetchManifests(id: $id)
        }
      """, %{"id" => service.id}, %{current_user: admin_user()})
    end

    test "non-admins cannot request manifests" do
      service = insert(:service)

      {:ok, %{errors: [_ | _]}} = run_query("""
        query Request($id: ID!) {
          fetchManifests(id: $id)
        }
      """, %{"id" => service.id}, %{current_user: insert(:user)})
    end
  end

  describe "serviceContext" do
    test "it can fetch the service context for a service" do
      context = insert(:service_context)
      user    = admin_user()
      scopes  = ~w(
        service.context.read
        getCluster
        createCluster
        deleteCluster
      )

      {:ok, %{data: %{"serviceContext" => found}}} = run_query("""
        query ServiceContext($name: String!) {
          serviceContext(name: $name) { id name }
        }
      """, %{"name" => context.name}, %{current_user: %{user | scopes: [build(:scope, apis: scopes)]}})

      assert found["id"] == context.id
      assert found["name"] == context.name
    end

    test "it will fail if scopes do not align" do
      context = insert(:service_context)
      user    = admin_user()
      scopes  = ~w(
        createCluster
        deleteCluster
        updateCluster
      )

      {:ok, %{errors: [_ | _]}} = run_query("""
        query ServiceContext($name: String!) {
          serviceContext(name: $name) { id name }
        }
      """, %{"name" => context.name}, %{current_user: %{user | scopes: [build(:scope, apis: scopes)]}})
    end
  end
end
