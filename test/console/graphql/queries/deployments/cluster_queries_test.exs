defmodule Console.GraphQl.Deployments.ClusterQueriesTest do
  use Console.DataCase, async: true
  alias Console.Deployments.{Compatibilities, Clusters}
  alias Prometheus.{Response, Data, Result}
  import KubernetesScaffolds
  use Mimic

  describe "clusters" do
    test "it can list clusters in the system" do
      clusters = insert_list(3, :cluster)

      {:ok, %{data: %{"clusters" => found}}} = run_query("""
        query {
          clusters(first: 5) {
            edges { node { id name } }
          }
        }
      """, %{}, %{current_user: admin_user()})

      found = from_connection(found)

      assert ids_equal(found, clusters)
      assert Enum.all?(found, & &1["name"])
    end

    test "it can filter by tags" do
      admin = admin_user()
      clusters = insert_list(2, :cluster, tags: [%{name: "t", value: "v"}, %{name: "t2", value: "v2"}])
      clusters2 = insert_list(2, :cluster, tags: [%{name: "t", value: "v"}, %{name: "t2", value: "v3"}])
      insert_list(2, :cluster)

      {:ok, %{data: %{"clusters" => found}}} = run_query("""
        query Clusters($tq: TagQuery!) {
          clusters(first: 5, tagQuery: $tq) {
            edges { node { id } }
          }
        }
      """, %{"tq" => %{"op" => "AND", "tags" => [
        %{"name" => "t", "value" => "v"},
        %{"name" => "t2", "value" => "v2"},
      ]}}, %{current_user: admin})

      assert from_connection(found)
             |> ids_equal(clusters)

      {:ok, %{data: %{"clusters" => found}}} = run_query("""
        query Clusters($tq: TagQuery!) {
          clusters(first: 5, tagQuery: $tq) {
            edges { node { id } }
          }
        }
      """, %{"tq" => %{"op" => "AND", "tags" => [
        %{"name" => "t", "value" => "v"},
      ]}}, %{current_user: admin})

      assert from_connection(found)
            |> ids_equal(clusters ++ clusters2)

      {:ok, %{data: %{"clusters" => found}}} = run_query("""
        query Clusters($tq: TagQuery!) {
          clusters(first: 5, tagQuery: $tq) {
            edges { node { id } }
          }
        }
      """, %{"tq" => %{"op" => "OR", "tags" => [
        %{"name" => "t", "value" => "v"},
        %{"name" => "t2", "value" => "v2"},
      ]}}, %{current_user: admin})

      assert from_connection(found)
             |> ids_equal(clusters ++ clusters2)
    end

    test "it can list clusters by health in the system" do
      clusters = insert_list(3, :cluster, pinged_at: Timex.now())
      others = insert_list(3, :cluster, pinged_at: Timex.now() |> Timex.shift(hours: -1))

      {:ok, %{data: %{"clusters" => found}}} = run_query("""
        query {
          clusters(first: 5, healthy: true) {
            edges { node { id name } }
          }
        }
      """, %{}, %{current_user: admin_user()})

      found = from_connection(found)

      assert ids_equal(found, clusters)
      assert Enum.all?(found, & &1["name"])

      {:ok, %{data: %{"clusters" => found}}} = run_query("""
        query {
          clusters(first: 5, healthy: false) {
            edges { node { id name } }
          }
        }
      """, %{}, %{current_user: admin_user()})

      found = from_connection(found)

      assert ids_equal(found, others)
      assert Enum.all?(found, & &1["name"])
    end

    test "it will respect rbac" do
      user = insert(:user)
      %{group: group} = insert(:group_member, user: user)
      clusters = insert_list(3, :cluster, read_bindings: [%{group_id: group.id}])
      other = insert(:cluster, write_bindings: [%{user_id: user.id}])
      insert_list(3, :cluster)

      {:ok, %{data: %{"clusters" => found}}} = run_query("""
        query {
          clusters(first: 10) { edges { node { id } } }
        }
      """, %{}, %{current_user: user})

      assert from_connection(found)
             |> ids_equal([other | clusters])

      {:ok, %{data: %{"clusters" => found}}} = run_query("""
        query {
          clusters(first: 10) { edges { node { id } } }
        }
      """, %{}, %{current_user: insert(:user)})

      assert from_connection(found) == []
    end
  end

  describe "cluster" do
    test "it can fetch a cluster by id" do
      cluster = insert(:cluster)

      {:ok, %{data: %{"cluster" => found}}} = run_query("""
        query cluster($id: ID!) {
          cluster(id: $id) { id }
        }
      """, %{"id" => cluster.id}, %{current_user: admin_user()})

      assert found["id"] == cluster.id
    end

    test "it can list remediations and their users for the clusters page" do
      query = File.read!("js/console/src/generated/persisted-queries/client.json")
              |> Jason.decode!()
              |> Map.get("operations")
              |> Enum.find_value(fn {_, %{"body" => body}} -> if body =~ ~r/query Clusters\(/, do: body end)

      provider = insert(:cluster_provider, cloud: "aws")
      users = insert_list(2, :user)
      clusters = for user <- [nil | users] do
        cluster = insert(:cluster, provider: provider)
        # without an id, as the migration which moved it off the cluster's columns stored them
        remediation = Console.drop_nils(%{min_priority: "high", window: 21_600, max_jobs: 3, user_id: user && user.id})
        Console.Repo.query!("UPDATE clusters SET remediation = $1 WHERE id = $2", [remediation, Ecto.UUID.dump!(cluster.id)])
        {cluster.id, user && user.id}
      end

      {:ok, %{data: %{"clusters" => found}} = res} = run_query(query, %{"first" => 10}, %{current_user: admin_user()})

      refute res[:errors]
      assert Map.new(from_connection(found), & {&1["id"], &1["remediation"]["user"]["id"]}) == Map.new(clusters)
    end

    test "it hides a remediation workbench the reader cannot access" do
      user = insert(:user)
      workbench = insert(:workbench, system_prompt: "secret prompt")
      cluster = insert(:cluster, read_bindings: [%{user_id: user.id}], remediation_workbench: workbench)

      {:ok, %{data: %{"cluster" => found}}} = run_query("""
        query cluster($id: ID!) {
          cluster(id: $id) {
            remediationWorkbench { id systemPrompt configuration { infrastructure { selfService } } }
          }
        }
      """, %{"id" => cluster.id}, %{current_user: user})

      assert found["remediationWorkbench"] == nil
    end

    test "it returns a remediation workbench the reader can access" do
      user = insert(:user)
      project = insert(:project, read_bindings: [%{user_id: user.id}])
      workbench = insert(:workbench, project: project, system_prompt: "visible prompt")
      cluster = insert(:cluster, read_bindings: [%{user_id: user.id}], remediation_workbench: workbench)

      {:ok, %{data: %{"cluster" => found}}} = run_query("""
        query cluster($id: ID!) {
          cluster(id: $id) {
            remediationWorkbench { id systemPrompt }
          }
        }
      """, %{"id" => cluster.id}, %{current_user: user})

      assert found["remediationWorkbench"]["id"] == workbench.id
      assert found["remediationWorkbench"]["systemPrompt"] == "visible prompt"
    end

    test "it can fetch extended support info from a cluster" do
      cluster = insert(:cluster, distro: :eks, current_version: "1.28")

      {:ok, %{data: %{"cluster" => found}}} = run_query("""
        query cluster($id: ID!) {
          cluster(id: $id) {
            id
            extendedSupport { extended extendedFrom }
          }
        }
      """, %{"id" => cluster.id}, %{current_user: admin_user()})

      assert found["id"] == cluster.id
      assert found["extendedSupport"]["extended"]
      assert found["extendedSupport"]["extendedFrom"]
    end

    test "it can fetch the upgrade plan summary for a cluster" do
      cluster = insert(:cluster, current_version: "1.33.1")
      insert(:runtime_service, cluster: cluster, name: "ingress-nginx", version: "1.13.0")

      {:ok, %{data: %{"cluster" => %{"upgradePlanSummary" => %{"blockingAddons" => [blocker]}}}}} = run_query("""
        query cluster($id: ID!) {
          cluster(id: $id) {
            upgradePlanSummary {
              blockingAddons {
                addon { name }
                fix { version releaseUrl }
              }
            }
          }
        }
      """, %{"id" => cluster.id}, %{current_user: admin_user()})

      assert blocker["addon"]["name"] == "ingress-nginx"
      assert is_binary(blocker["fix"]["version"])
      assert is_binary(blocker["fix"]["releaseUrl"])
    end

    test "it can sideload insight components" do
      cluster = insert(:cluster)
      components = insert_list(3, :cluster_insight_component, cluster: cluster)

      {:ok, %{data: %{"cluster" => found}}} = run_query("""
        query cluster($id: ID!) {
          cluster(id: $id) {
            id
            insightComponents { id }
          }
        }
      """, %{"id" => cluster.id}, %{current_user: admin_user()})

      assert found["id"] == cluster.id
      assert ids_equal(found["insightComponents"], components)
    end

    test "writers can query deploy tokens" do
      bot("console")
      user = insert(:user)
      cluster = insert(:cluster, write_bindings: [%{user_id: user.id}])

      {:ok, %{data: %{"cluster" => found}}} = run_query("""
        query cluster($id: ID!) {
          cluster(id: $id) { deployToken }
        }
      """, %{"id" => cluster.id}, %{current_user: user})

      # tokens are hashed at rest, so reading one rotates to a fresh token, and the prior one keeps working for now
      assert "deploy-" <> _ = found["deployToken"]
      refute found["deployToken"] == cluster.deploy_token
      assert Clusters.get_by_deploy_token(found["deployToken"]).id == cluster.id
      assert Clusters.get_by_deploy_token(cluster.deploy_token).id == cluster.id
      assert refetch(cluster).deploy_token == Console.Schema.TokenHash.hash(found["deployToken"])
    end

    test "non writers cannot query deploy tokens" do
      cluster = insert(:cluster)

      {:ok, %{errors: [_ | _]}} = run_query("""
        query cluster($id: ID!) {
          cluster(id: $id) { deployToken }
        }
      """, %{"id" => cluster.id}, %{current_user: insert(:user)})
    end

    test "it can fetch by deploy token" do
      cluster = insert(:cluster)
      revision = insert(:cluster_revision, cluster: cluster)

      {:ok, %{data: %{"cluster" => found}}} = run_query("""
        query {
          cluster {
            id
            revisions(first: 5) { edges { node { id } } }
          }
        }
      """, %{"id" => cluster.id}, %{cluster: cluster})

      assert found["id"] == cluster.id
      assert from_connection(found["revisions"])
             |> ids_equal([revision])
    end

    test "it can fetch runtime services" do
      user = insert(:user)
      cluster = insert(:cluster, read_bindings: [%{user_id: user.id}], current_version: "1.25")
      runtime = insert(:runtime_service, cluster: cluster, name: "ingress-nginx", version: "1.5.1")

      wait(Compatibilities.CloudAddOns)

      {:ok, %{data: %{"cluster" => found}}} = run_query("""
        query Cluster($id: ID!) {
          cluster(id: $id) {
            id
            runtimeServices {
              id
              name
              version
              addon { versions { version kube } }
              addonVersion {
                version
                kube
                blocking(kubeVersion: "1.25")
              }
            }
          }
        }
      """, %{"id" => cluster.id}, %{current_user: user})

      assert found["id"] == cluster.id
      [svc] = found["runtimeServices"]
      assert svc["id"] == runtime.id
      assert svc["name"] == "ingress-nginx"
      assert svc["addonVersion"]["blocking"]
      assert svc["addonVersion"]["kube"] == ~w(1.25 1.24 1.23)

      {:ok, %{data: %{"cluster" => found}}} = run_query("""
        query Cluster($id: ID!) {
          cluster(id: $id) {
            id
            runtimeServices {
              id
              name
              version
              addon { versions { version kube } }
              addonVersion {
                version
                kube
                blocking(kubeVersion: "1.24")
              }
            }
          }
        }
      """, %{"id" => cluster.id}, %{current_user: user})

      assert found["id"] == cluster.id
      [svc] = found["runtimeServices"]
      assert svc["id"] == runtime.id
      assert svc["name"] == "ingress-nginx"
      refute svc["addonVersion"]["blocking"]
      assert svc["addonVersion"]["kube"] == ~w(1.25 1.24 1.23)
    end

    test "it can fetch runtime services on weird semver boundaries" do
      user = insert(:user)
      cluster = insert(:cluster, read_bindings: [%{user_id: user.id}], current_version: "1.25")
      runtime = insert(:runtime_service, cluster: cluster, name: "cert-manager", version: "1.13.1")

      wait(Compatibilities.Table)

      {:ok, %{data: %{"cluster" => found}}} = run_query("""
        query Cluster($id: ID!) {
          cluster(id: $id) {
            id
            runtimeServices {
              id
              name
              version
              addon { versions { version kube } }
              addonVersion {
                version
                kube
                blocking(kubeVersion: "1.26")
              }
            }
          }
        }
      """, %{"id" => cluster.id}, %{current_user: user})

      assert found["id"] == cluster.id
      [svc] = found["runtimeServices"]
      assert svc["id"] == runtime.id
      assert svc["name"] == "cert-manager"
      assert svc["version"] == "1.13.1"
      refute svc["addonVersion"]["blocking"]
      assert svc["addonVersion"]["kube"] == ~w(1.27 1.26 1.25 1.24 1.23 1.22 1.21)
    end

    test "it can fetch cloud addons" do
      user = insert(:user)
      cluster = insert(:cluster, read_bindings: [%{user_id: user.id}], current_version: "1.30")
      addon = insert(:cloud_addon, cluster: cluster, name: "spacelift_workerpool-controller", version: "v0.25.0-eksbuild.1")

      wait(Compatibilities.CloudAddOns)

      {:ok, %{data: %{"cluster" => found}}} = run_query("""
        query Cluster($id: ID!) {
          cluster(id: $id) {
            id
            cloudAddons {
              id
              name
              version
              info {
                versions { version compatibilities }
              }
              versionInfo {
                version
                compatibilities
                blocking(kubeVersion: "1.31")
              }
            }
          }
        }
      """, %{"id" => cluster.id}, %{current_user: user})

      assert found["id"] == cluster.id
      [ca] = found["cloudAddons"]
      assert ca["id"] == addon.id
      assert ca["name"] == "spacelift_workerpool-controller"
      assert ca["versionInfo"]["blocking"]
      assert MapSet.new(ca["versionInfo"]["compatibilities"])
             |> MapSet.equal?(MapSet.new(~w(1.27 1.28 1.29 1.30)))
    end

    test "it can fetch cluster metrics" do
      user = admin_user()
      cluster = insert(:cluster)
      deployment_settings(prometheus_connection: %{url: "example.com"})

      expect(Req, :post, 1, fn _, _ ->
        {:ok, %Req.Response{status: 200, body: Poison.encode!(%{data: %{result: [
          %{values: [[1, "1"]]}
        ]}})}}
      end)


      {:ok, %{data: %{"cluster" => found}}} = run_query("""
        query cluster($id: ID!) {
          cluster(id: $id) {
            id
            clusterMetrics {
              cpu { values { timestamp value } }
            }
          }
        }
      """, %{"id" => cluster.id}, %{current_user: user})

      assert found["id"] == cluster.id
      refute Enum.empty?(found["clusterMetrics"]["cpu"])
    end

    test "it can fetch cluster usage metrics grouped by node" do
      user = admin_user()
      cluster = insert(:cluster)
      deployment_settings(prometheus_connection: %{url: "example.com"})

      expect(Req, :post, 6, fn _, opts ->
        [{"query", query} | _] = opts[:form]
        assert query =~ "sum by (node) ("
        assert query =~ ~s|cluster="#{cluster.handle}"|

        {:ok, %Req.Response{status: 200, body: Poison.encode!(%{data: %{result: [
          %{metric: %{node: "node-1"}, values: [[1, "1"]]}
        ]}})}}
      end)

      {:ok, %{data: %{"cluster" => found}}} = run_query("""
        query cluster($id: ID!) {
          cluster(id: $id) {
            id
            clusterUsageMetrics(groupBy: NODE) {
              __typename
              cpu { metric values { timestamp value } }
              memoryAllocatable { metric values { timestamp value } }
              networkReceive { metric values { timestamp value } }
              volumeUsage { metric values { timestamp value } }
              podsRunning { metric values { timestamp value } }
              restarts { metric values { timestamp value } }
            }
          }
        }
      """, %{"id" => cluster.id}, %{current_user: user})

      assert found["id"] == cluster.id
      metrics = found["clusterUsageMetrics"]

      for key <- ~w(cpu memoryAllocatable networkReceive volumeUsage podsRunning restarts) do
        assert hd(metrics[key])["metric"]["node"] == "node-1"
      end
    end

    test "it can fetch cluster component metrics" do
      user = admin_user()
      cluster = insert(:cluster)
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
      expect(Clusters, :api_discovery, fn _ -> %{} end)
      expect(Kazan, :run, fn _, _ -> {:ok, deployment("default", "nginx")} end)


      {:ok, %{data: %{"cluster" => found}}} = run_query("""
        query cluster($id: ID!) {
          cluster(id: $id) {
            id
            componentMetrics(group: "apps", version: "v1", kind: "Deployment", name: "nginx", namespace: "default") {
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
      """, %{"id" => cluster.id}, %{current_user: user})

      assert found["id"] == cluster.id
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

    test "it can fetch a cluster heat map" do
      user = admin_user()
      cluster = insert(:cluster)
      deployment_settings(prometheus_connection: %{url: "example.com"})

      expect(Req, :post, 2, fn _, _ ->
        {:ok, %Req.Response{status: 200, body: Poison.encode!(%{data: %{result: [
          %{value: [1, "1"]}
        ]}})}}
      end)

      {:ok, %{data: %{"cluster" => found}}} = run_query("""
        query cluster($id: ID!) {
          cluster(id: $id) {
            id
            heatMap {
              cpu { value { timestamp value } }
              memory { value { timestamp value } }
            }
          }
        }
      """, %{"id" => cluster.id}, %{current_user: user})

      assert found["id"] == cluster.id
      refute Enum.empty?(found["heatMap"]["cpu"])
      refute Enum.empty?(found["heatMap"]["memory"])
    end

    test "it can fetch cluster audit logs" do
      user    = admin_user()
      cluster = insert(:cluster)
      audits  = insert_list(3, :cluster_audit_log, cluster: cluster)

      {:ok, %{data: %{"cluster" => found}}} = run_query("""
        query cluster($id: ID!) {
          cluster(id: $id) {
            auditLogs(first: 5) {
              edges { node { id actor { id } } }
            }
          }
        }
      """, %{"id" => cluster.id}, %{current_user: user})

      logs = from_connection(found["auditLogs"])
      assert ids_equal(logs, audits)
      assert Enum.map(logs, & &1["actor"]["id"])
             |> ids_equal(Enum.map(audits, & &1.actor_id))
    end

    test "it can fetch cluster node metrics" do
      user = admin_user()
      cluster = insert(:cluster)
      deployment_settings(prometheus_connection: %{url: "example.com"})

      expect(Req, :post, 1, fn _, opts ->
        [{"query", query} | _] = opts[:form]
        assert query =~ ~s|cluster="#{cluster.handle}",node="some-node"|

        {:ok, %Req.Response{status: 200, body: Poison.encode!(%{data: %{result: [
          %{values: [[1, "1"]]}
        ]}})}}
      end)


      {:ok, %{data: %{"cluster" => found}}} = run_query("""
        query cluster($id: ID!) {
          cluster(id: $id) {
            id
            clusterNodeMetrics(node: "some-node") {
              cpu { values { timestamp value } }
            }
          }
        }
      """, %{"id" => cluster.id}, %{current_user: user})

      assert found["id"] == cluster.id
      refute Enum.empty?(found["clusterNodeMetrics"]["cpu"])
    end

    test "it only queries the selected node usage metrics, scoped to the node" do
      user = admin_user()
      cluster = insert(:cluster)
      deployment_settings(prometheus_connection: %{url: "example.com"})

      expect(Req, :post, 3, fn _, opts ->
        [{"query", query} | _] = opts[:form]
        assert query =~ ~s|cluster="#{cluster.handle}"|
        assert query =~ ~s|node="ip-10-0-1-2.ec2.internal"| or query =~ ~s|nodename="ip-10-0-1-2.ec2.internal"|
        if query =~ "kube_pod_container_resource_requests",
          do: assert(query =~ "sum by (namespace, pod) (")

        {:ok, %Req.Response{status: 200, body: Poison.encode!(%{data: %{result: [
          %{metric: %{mountpoint: "/"}, values: [[1, "0.5"]]}
        ]}})}}
      end)

      {:ok, %{data: %{"cluster" => found}}} = run_query("""
        query cluster($id: ID!) {
          cluster(id: $id) {
            id
            nodeUsageMetrics(node: "ip-10-0-1-2.ec2.internal", groupBy: POD) {
              cpuUtilization { values { timestamp value } }
              memoryRequests { values { timestamp value } }
              filesystemFullness { metric values { timestamp value } }
            }
          }
        }
      """, %{"id" => cluster.id}, %{current_user: user})

      metrics = found["nodeUsageMetrics"]
      assert hd(metrics["filesystemFullness"])["metric"]["mountpoint"] == "/"
      refute Enum.empty?(metrics["cpuUtilization"])
      refute Enum.empty?(metrics["memoryRequests"])
    end

    test "it rejects node names that could inject promql" do
      user = admin_user()
      cluster = insert(:cluster)
      deployment_settings(prometheus_connection: %{url: "example.com"})

      reject(Req, :post, 2)

      {:ok, %{errors: [%{message: message} | _]}} = run_query("""
        query cluster($id: ID!) {
          cluster(id: $id) {
            id
            nodeUsageMetrics(node: "x\\"} or vector(1) or up{a=\\"") {
              cpu { values { timestamp value } }
            }
          }
        }
      """, %{"id" => cluster.id}, %{current_user: user})

      assert message =~ "invalid node name"
    end

    test "it can filter by upgradeability" do
      user = admin_user()
      cluster = insert(:cluster)
      upgradeable = insert(:cluster, upgrade_plan: %{compatibilities: true, kubelet_skew: true, deprecations: true})
      unupgradeable = insert(:cluster, upgrade_plan: %{compatibilities: false, kubelet_skew: true, deprecations: true})

      {:ok, %{data: %{"clusters" => found}}} = run_query("""
        query {
          clusters(first: 5, upgradeable: true) {
            edges { node { id } }
          }
        }
      """, %{}, %{current_user: user})

      assert from_connection(found)
             |> ids_equal([upgradeable])


      {:ok, %{data: %{"clusters" => found}}} = run_query("""
        query {
          clusters(first: 5, upgradeable: false) {
            edges { node { id } }
          }
        }
      """, %{}, %{current_user: user})

      assert from_connection(found)
            |> ids_equal([cluster, unupgradeable])
    end

    test "it respects rbac" do
      user = insert(:user)
      cluster = insert(:cluster, read_bindings: [%{user_id: user.id}])

      {:ok, %{data: %{"cluster" => found}}} = run_query("""
        query cluster($id: ID!) {
          cluster(id: $id) { id }
        }
      """, %{"id" => cluster.id}, %{current_user: user})

      assert found["id"] == cluster.id

      {:ok, %{errors: [_ | _]}} = run_query("""
        query cluster($id: ID!) {
          cluster(id: $id) { id }
        }
      """, %{"id" => cluster.id}, %{current_user: insert(:user)})
    end

    test "it can fetch policy constraints for a cluster" do
      cluster = insert(:cluster)
      constraints = insert_list(3, :policy_constraint, cluster: cluster)

      {:ok, %{data: %{"cluster" => found}}} = run_query("""
        query cluster($id: ID!) {
          cluster(id: $id) {
            policyConstraints(first: 5) {
              edges { node { id } }
            }
          }
        }
      """, %{"id" => cluster.id}, %{current_user: admin_user()})

      assert from_connection(found["policyConstraints"])
             |> ids_equal(constraints)
    end

    test "it can fetch pinned custom resources for a cluster" do
      cluster = insert(:cluster)
      first = insert_list(2, :pinned_custom_resource, cluster: cluster)
      second = insert_list(3, :pinned_custom_resource, cluster_id: nil, cluster: nil)

      {:ok, %{data: %{"cluster" => found}}} = run_query("""
        query Cluster($id: ID!) {
          cluster(id: $id) {
            pinnedCustomResources { id }
          }
        }
      """, %{"id" => cluster.id}, %{current_user: admin_user()})

      assert ids_equal(found["pinnedCustomResources"], first ++ second)
    end

    test "it can fetch a network graph for a cluster" do
      cluster = insert(:cluster, operational_layout: %{service_mesh: :istio})
      deployment_settings(prometheus_connection: %{host: "https://prom.example.com"})

      expect(Console.Mesh.Prometheus, :query, fn _, _, _ ->
        {:ok,
          %Response{data: %Data{result: [
            %Result{metric: metric("from", "default"), value: [DateTime.utc_now(), "13324.0"]}
          ]}}
        }
      end)

      expect(Console.Mesh.Prometheus, :query, fn _, _, _ ->
        {:ok,
          %Response{data: %Data{result: [
            %Result{metric: metric("from", "default"), value: [DateTime.utc_now(), "13324.0"]}
          ]}}
        }
      end)

      {:ok, %{data: %{"cluster" => %{"networkGraph" => [edge]}}}} = run_query("""
        query Cluster($id: ID!) {
          cluster(id: $id) {
            networkGraph(namespace: "default") {
              id
              from { id name namespace service }
              to { id name namespace service }
              statistics { bytes }
            }
          }
        }
      """, %{"id" => cluster.id}, %{current_user: admin_user()})

      assert edge["id"]
      assert edge["from"]["id"]
      assert edge["from"]["name"] == "nginx"
      assert edge["from"]["namespace"] == "from"
      assert edge["to"]["id"]
      assert edge["to"]["name"] == "nginx"
      assert edge["to"]["namespace"] == "default"

      assert trunc(edge["statistics"]["bytes"]) == 13324
    end

    test "it can list deprecated custom resources for a cluster" do
      cluster = insert(:cluster)
      crds = insert_list(3, :deprecated_custom_resource, cluster: cluster)
      insert_list(3, :deprecated_custom_resource)

      {:ok, %{data: %{"cluster" => found}}} = run_query("""
        query Cluster($id: ID!) {
          cluster(id: $id) {
            deprecatedCrds(first: 5) { edges { node { id } } }
          }
        }
      """, %{"id" => cluster.id}, %{current_user: admin_user()})

      assert from_connection(found["deprecatedCrds"])
             |> ids_equal(crds)
    end
  end

  describe "kubernetesVersionInfo" do
    test "it can fetch kubernetes version info" do
      user = admin_user()


      {:ok, %{data: %{"kubernetesVersionInfo" => found}}} = run_query("""
        query {
          kubernetesVersionInfo(distro: EKS) {
            distro
            version
            extended
          }
        }
      """, %{}, %{current_user: user})

      refute Enum.empty?(found)
      assert Enum.any?(found, & &1["extended"])
      assert Enum.any?(found, & !&1["extended"])
    end
  end

  describe "runtimeService" do
    test "it can fetch an individual runtime service by id" do
      user = insert(:user)
      cluster = insert(:cluster, read_bindings: [%{user_id: user.id}], current_version: "1.25")
      runtime = insert(:runtime_service, cluster: cluster, name: "ingress-nginx", version: "1.5.1")

      {:ok, %{data: %{"runtimeService" => rs}}} = run_query("""
        query Runtime($id: ID!) {
          runtimeService(id: $id) {
            id
            addon { versions { version kube } }
          }
        }
      """, %{"id" => runtime.id}, %{current_user: user})

      assert rs["id"] == runtime.id
      # assert rs["addon"]["readme"]
    end

    test "users w/o cluster read cannot fetch a runtime service by id" do
      user = insert(:user)
      cluster = insert(:cluster, current_version: "1.25")
      runtime = insert(:runtime_service, cluster: cluster, name: "ingress-nginx", version: "1.5.1")

      {:ok, %{errors: [_ | _]}} = run_query("""
        query Runtime($id: ID!) {
          runtimeService(id: $id) {
            id
            addon {
              versions { version kube }
            }
          }
        }
      """, %{"id" => runtime.id}, %{current_user: user})
    end
  end


  describe "clusterProviders" do
    test "it will list cluster providers" do
      user = admin_user()
      providers = for cloud <- ~w(aws gcp azure),
        do: insert(:cluster_provider, cloud: cloud)

      {:ok, %{data: %{"clusterProviders" => found}}} = run_query("""
        query {
          clusterProviders(first: 5) { edges { node { id supportedVersions } } }
        }
      """, %{}, %{current_user: user})

      assert from_connection(found)
             |> ids_equal(providers)
      refute from_connection(found)
             |> Enum.any?(&Enum.empty?(&1["supportedVersions"]))
    end

    test "it will respect rbac" do
      user = insert(:user)
      %{group: group} = insert(:group_member, user: user)
      providers = insert_list(3, :cluster_provider, write_bindings: [%{group_id: group.id}])
      other = insert(:cluster_provider, read_bindings: [%{user_id: user.id}])
      insert_list(3, :cluster_provider)

      {:ok, %{data: %{"clusterProviders" => found}}} = run_query("""
        query {
          clusterProviders(first: 10) { edges { node { id } } }
        }
      """, %{}, %{current_user: user})

      assert from_connection(found)
             |> ids_equal([other | providers])

      {:ok, %{data: %{"clusterProviders" => found}}} = run_query("""
        query {
          clusterProviders(first: 10) { edges { node { id } } }
        }
      """, %{}, %{current_user: insert(:user)})

      assert from_connection(found) == []
    end
  end

  describe "clusterProvider" do
    test "it can fetch a cluster provider by id" do
      admin = admin_user()
      provider = insert(:cluster_provider)

      {:ok, %{data: %{"clusterProvider" => updated}}} = run_query("""
        query provider($id: ID!) {
          clusterProvider(id: $id) { id }
        }
      """, %{"id" => provider.id}, %{current_user: admin})

      assert updated["id"] == provider.id
    end

    test "it respects rbac" do
      admin = insert(:user)
      provider = insert(:cluster_provider)

      {:ok, %{errors: [_ | _]}} = run_query("""
        query provider($id: ID!) {
          clusterProvider(id: $id) { id }
        }
      """, %{"id" => provider.id}, %{current_user: admin})
    end
  end

  describe "myCluster" do
    test "it can fetch a cluster back by deploy token" do
      cluster = insert(:cluster)

      {:ok, %{data: %{"myCluster" => found}}} = run_query("""
        query {
          myCluster {
            id
            supportedAddons
          }
        }
      """, %{}, %{cluster: cluster})

      {:ok, addons} = Console.Deployments.Compatibilities.Table.all()

      assert found["id"] == cluster.id
      assert found["supportedAddons"] == addons
    end

    test "it resolves whether agents are enabled from the cluster and its project" do
      for {cluster, allow, enabled} <- [
        {insert(:cluster), false, false},
        {insert(:cluster, self: true), true, true},
        {insert(:cluster, project: insert(:project, allow_agents: true)), false, true}
      ] do
        {:ok, %{data: %{"myCluster" => found}}} = run_query("""
          query {
            myCluster {
              allowAgents
              agentsEnabled
            }
          }
        """, %{}, %{cluster: cluster})

        assert found["allowAgents"] == allow
        assert found["agentsEnabled"] == enabled
      end
    end
  end

  describe "tokenExchange" do
    # what KAS asks when it can't check a token itself
    defp exchange(cluster, token) do
      run_query("""
        query Exchange($token: String!) {
          tokenExchange(token: $token) { id email }
        }
      """, %{"token" => "plrl:#{cluster.id}:#{token}"})
    end

    test "the console's own user only gets in with what the console minted to reach the cluster itself" do
      bot = insert(:user, email: "console@plural.sh")
      cluster = insert(:cluster)

      # the console's own path to KAS
      %Kazan.Server{auth: %{token: "plrl:" <> rest}} = Console.Deployments.Clusters.control_plane(cluster)
      [_, internal] = String.split(rest, ":", parts: 2)
      assert {:ok, %{data: %{"tokenExchange" => %{"email" => "console@plural.sh"}}}} = exchange(cluster, internal)

      # the same user by every other way in
      {:ok, exchanged, _} = Console.Guardian.encode_and_sign(bot, %{"scopes" => []}, ttl: {1, :hour})
      {:ok, forged, _} = Console.Guardian.encode_and_sign(bot, %{"plrl.internal" => true})
      access = insert(:access_token, user: bot)

      for token <- [exchanged, forged, access.token] do
        assert {:ok, %{errors: [_ | _]}} = exchange(cluster, token)
      end
    end

    test "bootstrap tokens can't be used against a cluster" do
      token = insert(:bootstrap_token)
      cluster = insert(:cluster, project: token.project)

      assert {:ok, %{errors: [_ | _]}} = exchange(cluster, token.token)
    end

    test "scoped tokens need cluster.write on the cluster" do
      user = insert(:user)
      [cluster, other] = insert_list(2, :cluster)
      jwt = fn scopes ->
        {:ok, jwt, _} = Console.Guardian.encode_and_sign(user, %{"scopes" => scopes})
        jwt
      end

      for token <- [
        insert(:access_token, user: user, scopes: [%{api: "service.read"}]).token,
        insert(:access_token, user: user, scopes: [%{api: "cluster.write", identifier: other.id}]).token,
        jwt.(["cluster.read"])
      ] do
        assert {:ok, %{errors: [_ | _]}} = exchange(cluster, token)
      end

      for token <- [
        insert(:access_token, user: user, scopes: [%{api: "cluster.write", identifier: cluster.id}]).token,
        jwt.(["cluster.write"]),
        jwt.([])
      ] do
        assert {:ok, %{data: %{"tokenExchange" => %{"id" => _}}}} = exchange(cluster, token)
      end
    end

    test "nobody else needs it" do
      user = insert(:user)
      cluster = insert(:cluster, read_bindings: [%{user_id: user.id}])
      {:ok, jwt, _} = Console.Guardian.encode_and_sign(user)
      access = insert(:access_token, user: user)

      for token <- [jwt, access.token] do
        assert {:ok, %{data: %{"tokenExchange" => %{"email" => email}}}} = exchange(cluster, token)
        assert email == user.email
      end
    end

    test "it can exchange a kubeconfig token for a user if they have access to the given cluster" do
      user = insert(:user)
      cluster = insert(:cluster, read_bindings: [%{user_id: user.id}])
      token = insert(:access_token, user: user)

      {:ok, %{data: %{"tokenExchange" => found}}} = run_query("""
        query Exchange($token: String!) {
          tokenExchange(token: $token) { id }
        }
      """, %{"token" => "plrl:#{cluster.id}:#{token.token}"})

      assert found["id"] == user.id
    end

    # test "if the user doesn't have access it will error" do
    #   user = insert(:user)
    #   cluster = insert(:cluster)
    #   token = insert(:access_token, user: user)

    #   {:ok, %{errors: [_ | _]}} = run_query("""
    #     query Exchange($token: String!) {
    #       tokenExchange(token: $token) { id }
    #     }
    #   """, %{"token" => "plrl:#{cluster.id}:#{token.token}"})
    # end

    test "if the token is invalid it will error" do
      user = insert(:user)
      cluster = insert(:cluster, read_bindings: [%{user_id: user.id}])

      {:ok, %{errors: [_ | _]}} = run_query("""
        query Exchange($token: String!) {
          tokenExchange(token: $token) { id }
        }
      """, %{"token" => "plrl:#{cluster.id}:console-bogus"})
    end

    test "if the cluster doesn't exist it will error" do
      user = insert(:user)
      token = insert(:access_token, user: user)

      {:ok, %{errors: [_ | _]}} = run_query("""
        query Exchange($token: String!) {
          tokenExchange(token: $token) { id }
        }
      """, %{"token" => "plrl:#{Ecto.UUID.generate()}:#{token.token}"})
    end
  end

  describe "clusterStatuses" do
    test "it can aggregate statuses for all visible clusters" do
      admin = admin_user()
      insert_list(2, :cluster, pinged_at: Timex.now())
      insert_list(3, :cluster, pinged_at: Timex.now() |> Timex.shift(days: -1))
      insert(:cluster)

      {:ok, %{data: %{"clusterStatuses" => res}}} = run_query("""
        query {
          clusterStatuses {
            healthy
            count
          }
        }
      """, %{}, %{current_user: admin})

      assert length(res) == 2
      as_map = Map.new(res, & {&1["healthy"], &1})
      assert as_map[true]["count"] == 2
      assert as_map[false]["count"] == 4
    end

    test "it agrees with the healthy filter and each cluster's health, and supports tag queries" do
      admin = admin_user()
      # pinged 30m ago with the default 2m interval, so unhealthy despite being within 120 minutes
      stale = insert(:cluster, ping_interval: 120, pinged_at: Timex.now() |> Timex.shift(minutes: -30))
      fresh = insert(:cluster, ping_interval: 120, pinged_at: Timex.now() |> Timex.shift(minutes: -1))
      never = insert(:cluster)
      other = insert(:cluster, ping_interval: 120, pinged_at: Timex.now() |> Timex.shift(minutes: -30))
      for c <- [stale, fresh, never], do: insert(:tag, cluster: c, name: "env", value: "prod")
      insert(:tag, cluster: stale, name: "tier", value: "dev")
      insert(:tag, cluster: other, name: "env", value: "dev")

      for {cluster, healthy} <- [{stale, false}, {fresh, true}, {never, false}],
        do: assert Console.Schema.Cluster.healthy?(refetch(cluster)) == healthy

      tq = %{"op" => "OR", "tags" => [%{"name" => "env", "value" => "prod"}, %{"name" => "tier", "value" => "dev"}]}

      {:ok, %{data: %{"clusterStatuses" => res, "upgradeStatistics" => stats}}} = run_query("""
        query Statuses($tagQuery: TagQuery) {
          clusterStatuses(tagQuery: $tagQuery) { healthy count }
          upgradeStatistics(tagQuery: $tagQuery) { count }
        }
      """, %{"tagQuery" => tq}, %{current_user: admin})

      assert Map.new(res, & {&1["healthy"], &1["count"]}) == %{true => 1, false => 2}
      assert stats["count"] == 3

      {:ok, %{data: %{"clusters" => found}}} = run_query("""
        query Clusters($tagQuery: TagQuery) {
          clusters(first: 5, healthy: false, tagQuery: $tagQuery) { edges { node { id } } }
        }
      """, %{"tagQuery" => tq}, %{current_user: admin})

      assert ids_equal(from_connection(found), [stale, never])
    end
  end

  describe "upgradeStatistics" do
    test "it can aggregate statuses for all visible clusters" do
      admin = admin_user()
      vsn = Console.Deployments.Settings.kube_vsn()
      compliant = Console.Deployments.KubeVersions.Table.compliant_versions()
      eks_compliant = Version.parse!("#{compliant[:eks]}.0")
      %{minor: min} = parsed = Version.parse!("#{vsn}.0")
      insert_list(2, :cluster,
        current_version: Version.to_string(%{parsed | minor: min -  1}),
        pinged_at: Timex.now(),
        upgrade_plan: %{compatibilities: true, kubelet_skew: true, deprecations: true}
      )
      insert_list(2, :cluster, distro: :gke, current_version: "#{compliant[:gke]}.2", pinged_at: Timex.now())
      insert_list(3, :cluster, current_version: Version.to_string(parsed), pinged_at: Timex.now() |> Timex.shift(days: -1))
      insert_list(2, :cluster, distro: :eks, current_version: Version.to_string(%{eks_compliant | minor: eks_compliant.minor - 1}))

      {:ok, %{data: %{"upgradeStatistics" => res}}} = run_query("""
        query {
          upgradeStatistics {
            upgradeable
            compliant
            latest
            count
          }
        }
      """, %{}, %{current_user: admin})

      assert res["count"] == 9
      assert res["upgradeable"] == 2
      assert res["compliant"] == 7
      assert res["latest"] == 3
    end
  end

  describe "tags" do
    test "it can list cluster tag names and values" do
      user = insert(:user)
      cluster = insert(:cluster)
      insert(:tag, cluster: cluster, name: "first", value: "value")
      insert(:tag, cluster: cluster, name: "second", value: "value")
      insert(:tag, cluster: build(:cluster), name: "first", value: "value2")

      {:ok, %{data: %{"tags" => ["first", "second"]}}} = run_query("""
        query {
          tags
        }
      """, %{}, %{current_user: user})

      {:ok, %{data: %{"tags" => ["value", "value2"]}}} = run_query("""
        query {
          tags(tag: "first")
        }
      """, %{}, %{current_user: user})
    end
  end

  describe "tagPairs" do
    test "it can list cluster tag names and values" do
      user = insert(:user)
      cluster = insert(:cluster)
      t1 = insert(:tag, cluster: cluster, name: "first", value: "value")
      t2 = insert(:tag, cluster: cluster, name: "second", value: "value")
      t3 = insert(:tag, cluster: build(:cluster), name: "first", value: "value2")

      {:ok, %{data: %{"tagPairs" => tags}}} = run_query("""
        query {
          tagPairs(first: 5) {
            edges { node { id } }
          }
        }
      """, %{}, %{current_user: user})

      assert from_connection(tags)
             |> ids_equal([t1, t2, t3])

      {:ok, %{data: %{"tagPairs" => tags}}} = run_query("""
        query Tags($q: String) {
          tagPairs(q: $q, first: 5) {
            edges { node { id } }
          }
        }
      """, %{"q" => "first"}, %{current_user: user})

      assert from_connection(tags)
             |> ids_equal([t1, t3])
    end
  end

  describe "clusterUsages" do
    test "it can list usage information for clusters" do
      clusters = insert_list(3, :cluster_usage)

      {:ok, %{data: %{"clusterUsages" => found}}} = run_query("""
        query {
          clusterUsages(first: 5) {
            edges { node { id } }
          }
        }
      """, %{}, %{current_user: admin_user()})

      assert from_connection(found)
             |> ids_equal(clusters)
    end
  end

  describe "clusterUsage" do
    test "it can fetch a cluster by usage" do
      usage = insert(:cluster_usage)
      nsu = insert_list(4, :cluster_namespace_usage, cluster: usage.cluster)
      sr = insert_list(3, :cluster_scaling_recommendation, cluster: usage.cluster)
      hist = for i <- 1..3 do
        insert(:cluster_usage_history,
          cluster: usage.cluster,
          timestamp: Timex.now() |> Timex.shift(days: -i)
        )
      end

      {:ok, %{data: %{"clusterUsage" => found}}} = run_query("""
        query Usage($id: ID!) {
          clusterUsage(id: $id) {
            id
            namespaces(first: 5) {
              edges { node { id } }
            }
            recommendations(first: 5) {
              edges { node { id } }
            }
            history(first: 5) {
              edges { node { id } }
            }
          }
        }
      """, %{"id" => usage.id}, %{current_user: admin_user()})

      assert found["id"] == usage.id
      assert from_connection(found["namespaces"])
             |> ids_equal(nsu)
      assert from_connection(found["recommendations"])
             |> ids_equal(sr)
      assert from_connection(found["history"])
             |> ids_equal(hist)
    end
  end

  describe "clusterRegistration" do
    test "bootstrap token creators can read" do
      user = bootstrap_user()
      reg  = insert(:cluster_registration, creator: user)

      {:ok, %{data: %{"clusterRegistration" => found}}} = run_query("""
        query Reg($id: ID!) {
          clusterRegistration(id: $id) { id }
        }
      """, %{"id" => reg.id}, %{current_user: user})

      assert found["id"] == reg.id
    end

    test "bootstrap token creators can read by machine id" do
      user = bootstrap_user()
      reg  = insert(:cluster_registration, creator: user)

      {:ok, %{data: %{"clusterRegistration" => found}}} = run_query("""
        query Reg($machineId: String!) {
          clusterRegistration(machineId: $machineId) { id }
        }
      """, %{"machineId" => reg.machine_id}, %{current_user: user})

      assert found["id"] == reg.id
    end
  end

  describe "clusterRegistrations" do
    test "it can list" do
      regs = insert_list(3, :cluster_registration)

      {:ok, %{data: %{"clusterRegistrations" => found}}} = run_query("""
        query {
          clusterRegistrations(first: 5) {
            edges { node { id } }
          }
        }
      """, %{}, %{current_user: insert(:user)})

      assert from_connection(found)
             |> ids_equal(regs)
    end
  end

  describe "clusterIsoImage" do
    test "bootstrap token creators can read" do
      user = bootstrap_user()
      reg  = insert(:cluster_iso_image, creator: user, project: user.bootstrap.project)

      {:ok, %{data: %{"clusterIsoImage" => found}}} = run_query("""
        query ISO($id: ID!) {
          clusterIsoImage(id: $id) { id }
        }
      """, %{"id" => reg.id}, %{current_user: user})

      assert found["id"] == reg.id
    end

    test "bootstrap token creators can read by machine id" do
      user = bootstrap_user()
      iso  = insert(:cluster_iso_image, creator: user, project: user.bootstrap.project)

      {:ok, %{data: %{"clusterIsoImage" => found}}} = run_query("""
        query ISO($image: String!) {
          clusterIsoImage(image: $image) { id }
        }
      """, %{"image" => iso.image}, %{current_user: user})

      assert found["id"] == iso.id
    end
  end

  describe "clusterIsoImages" do
    test "project writers can list" do
      user = insert(:user)
      project = insert(:project, write_bindings: [%{user_id: user.id}])
      isos = insert_list(3, :cluster_iso_image, project: project)
      insert_list(2, :cluster_iso_image)

      {:ok, %{data: %{"clusterIsoImages" => found}}} = run_query("""
        query {
          clusterIsoImages(first: 5) {
            edges { node { id } }
          }
        }
      """, %{}, %{current_user: user})

      assert from_connection(found)
             |> ids_equal(isos)
    end

    test "non-project writers cannot list" do
      insert_list(3, :cluster_iso_image)

      {:ok, %{data: %{"clusterIsoImages" => %{"edges" => []}}}} = run_query("""
        query {
          clusterIsoImages(first: 5) {
            edges { node { id } }
          }
        }
      """, %{}, %{current_user: insert(:user)})
    end
  end


  describe "kubernetesChangelog" do
    test "it can fetch the changelog for a given kubernetes version" do
      {:ok, %{data: %{"kubernetesChangelog" => found}}} = run_query("""
        query {
          kubernetesChangelog(version: "1.34") {
            version
            majorChanges
            breakingChanges
            deprecations
            removals
            features
            bugFixes
            apiUpdates
          }
        }
      """, %{}, %{current_user: admin_user()})

      assert found["version"] == "1.34"
      refute Enum.empty?(found["majorChanges"])
      refute Enum.empty?(found["breakingChanges"])
      refute Enum.empty?(found["deprecations"])
      refute Enum.empty?(found["removals"])
      refute Enum.empty?(found["features"])
      refute Enum.empty?(found["bugFixes"])
      refute found["apiUpdates"]
    end

    test "it serializes api updates from the kubernetes 1.36 changelog" do
      {:ok, %{data: %{"kubernetesChangelog" => found}}} = run_query("""
        query {
          kubernetesChangelog(version: "1.36") {
            version
            apiUpdates
          }
        }
      """, %{}, %{current_user: admin_user()})

      assert found["version"] == "1.36"
      assert found["apiUpdates"] == [
               "admissionregistration / policies: `MutatingAdmissionPolicy` is GA (v1) and enabled by default; plus optional manifest-based admission configuration via AdmissionConfiguration static manifests.",
               "resource.k8s.io (DRA): Multiple versioned capabilities: v1beta* for core DRA features (binding conditions, taints/tolerations) and v1alpha1 APIs like ResourcePoolStatusRequest; also introduces granular RBAC requirements when `DRAResourceClaimGranularStatusAuthorization` is enabled.",
               "scheduling.k8s.io/v1alpha2: Introduces the newer Workload/PodGroup API version; v1alpha1 Workload removed, so controllers/schedulers integrating these must update.",
               "storage.k8s.io: VolumeAttributesClass locked enabled and preferred storage version updated to `storage.k8s.io/v1`; SnapshotMetadataService promoted to v1beta1 (v1alpha1 removed)."
             ]
    end
  end

  describe "projectUsageHistory" do
    test "it can list aggregated usage history for a project" do
      user = admin_user()
      user2 = insert(:user)
      project = insert(:project, read_bindings: [%{user_id: user2.id}])
      project2 = insert(:project)

      times = Map.new(1..3, & {&1, Timex.now() |> Timex.shift(days: -&1)})

      clusters = insert_list(3, :cluster, project: project)
      for cluster <- clusters do
        for i <- 1..3 do
          insert(:cluster_usage_history,
            cluster: cluster,
            timestamp: times[i],
            cpu: 50,
            memory: 50,
            cpu_cost: 50,
            memory_cost: 50,
            gpu_cost: 50,
            ingress_cost: 50,
            load_balancer_cost: 50,
            egress_cost: 50,
            node_cost: 50,
            storage_cost: 50,
            control_plane_cost: 50
          )
        end
      end

      clusters = insert_list(3, :cluster, project: project2)
      for cluster <- clusters do
        for i <- 1..3 do
          insert(:cluster_usage_history,
            cluster: cluster,
            timestamp: times[i],
            cpu: 100,
            memory: 100,
            cpu_cost: 100,
            memory_cost: 100,
            gpu_cost: 100,
            ingress_cost: 100,
            load_balancer_cost: 100,
            egress_cost: 100,
            node_cost: 100,
            storage_cost: 100,
            control_plane_cost: 100
          )
        end
      end

      {:ok, %{data: %{"projectUsageHistory" => found}}} = run_query("""
        query {
          projectUsageHistory(first: 100) {
            edges {
              node {
                timestamp
                cpu
                memory
                cpuCost
                memoryCost
                gpuCost
                ingressCost
                loadBalancerCost
                egressCost
                nodeCost
                storageCost
                controlPlaneCost
                projectId
              }
            }
          }
        }
      """, %{}, %{current_user: user})

      fields = ~w(
        cpu
        memory
        cpuCost
        memoryCost
        gpuCost
        ingressCost
        loadBalancerCost
        egressCost
        nodeCost
        storageCost
        controlPlaneCost
      )

      assert length(from_connection(found)) == 6

      for h <- from_connection(found) do
        for field <- fields do
          assert h["timestamp"]
          assert h[field] == if h["projectId"] == project.id, do: 150, else: 300
        end
      end

      {:ok, %{data: %{"projectUsageHistory" => found}}} = run_query("""
        query {
          projectUsageHistory(first: 100) {
            edges {
              node {
                timestamp
                cpu
                memory
                cpuCost
                memoryCost
                gpuCost
                ingressCost
                loadBalancerCost
                egressCost
                nodeCost
                storageCost
                controlPlaneCost
                projectId
              }
            }
          }
        }
      """, %{}, %{current_user: Console.Services.Rbac.preload(user2)})

      assert length(from_connection(found)) == 3

      for h <- from_connection(found) do
        for field <- fields do
          assert h["timestamp"]
          assert h["projectId"] == project.id
          assert h[field] == 150
        end
      end
    end
  end

  defp wait(module) do
    Stream.repeatedly(fn -> module.ping() end)
    |> Stream.take(10)
    |> Stream.map(fn v ->
      :timer.sleep(200)
      v
    end)
    |> Enum.find(& &1)
  end

  defp metric(source, destination) do
    %{
      "source_workload" => "nginx",
      "source_workload_namespace" => source,
      "destination_workload" => "nginx",
      "destination_workload_namespace" => destination
    }
  end
end
