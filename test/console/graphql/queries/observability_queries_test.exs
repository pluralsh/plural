defmodule Console.GraphQl.ObservabilityQueriesTest do
  use Console.DataCase, async: false
  alias Kube.Dashboard
  use Mimic
  import KubernetesScaffolds
  import ElasticsearchUtils

  setup :set_mimic_global

  @host Application.compile_env(:elasticsearch, :host)
  @index Application.compile_env(:elasticsearch, :index)

  describe "dashboards" do
    test "it can list dashboards for a repo" do
      user = insert(:user)
      role = insert(:role, repositories: ["*"], permissions: %{read: true})
      insert(:role_binding, role: role, user: user)
      expect(Kazan, :run, fn _ -> {:ok, %Kube.Dashboard.List{items: [dashboard()]}} end)

      {:ok, %{data: %{"dashboards" => [found]}}} = run_query("""
        query Dashboards($repo: String!) {
          dashboards(repo: $repo) {
            id
            spec {
              name
              description
              timeslices
              graphs {
                queries {
                  query
                  legend
                }
                name
              }
            }
          }
        }
      """, %{"repo" => "repo"}, %{current_user: user})

      assert found["id"] == "dashboard"
      assert found["spec"]["name"] == "dashboard"
      assert found["spec"]["timeslices"] == ["10m"]
      assert found["spec"]["description"] == "description"
      assert found["spec"]["graphs"] == [
        %{
          "name" => "queries",
          "queries" => [%{"query" => "some-query", "legend" => "legend"}]
        },
        %{
          "name" => "formatted",
          "queries" => [%{"query" => "formatted-query", "legend" => nil}]
        }
      ]
    end
  end

  describe "dashboard" do
    test "it can fetch a dashboard for a repo" do
      user = insert(:user)
      role = insert(:role, repositories: ["*"], permissions: %{read: true})
      insert(:role_binding, role: role, user: user)
      expect(Kazan, :run, fn _ -> {:ok, dashboard()} end)
      expect(Req, :post, 3, fn _, opts ->
        case opts[:form] do
          [{"query", "label-q"}, _, _, _] ->
            {:ok, %Req.Response{status: 200, body: Poison.encode!(%{data: %{result: [%{metric: %{other: "l"}}]}})}}
          [{"query", "some-query"}, _, _, _] ->
            {:ok, %Req.Response{status: 200, body: Poison.encode!(%{data: %{result: [
              %{values: [[1, "1"]]}
            ]}})}}
          [{"query", "formatted-query"}, _, _, _] ->
            {:ok, %Req.Response{status: 200, body: Poison.encode!(%{data: %{result: [
              %{metric: %{"var" => "val"}, values: [[1, "1"]]},
              %{metric: %{"var" => "val2"}, values: [[1, "1"]]}
            ]}})}}
        end
      end)

      {:ok, %{data: %{"dashboard" => found}}} = run_query("""
        query Dashboards($repo: String!, $name: String!) {
          dashboard(repo: $repo, name: $name) {
            id
            spec {
              name
              description
              timeslices
              labels {
                name
                values
              }
              graphs {
                queries {
                  query
                  legend
                  results {
                    timestamp
                    value
                  }
                }
                name
              }
            }
          }
        }
      """, %{"repo" => "repo", "name" => "name"}, %{current_user: user})

      assert found["id"] == "dashboard"
      assert found["spec"]["name"] == "dashboard"
      assert found["spec"]["timeslices"] == ["10m"]
      assert found["spec"]["description"] == "description"
      assert found["spec"]["labels"] == [
        %{"name" => "label", "values" => ["value"]},
        %{"name" => "other", "values" => ["l"]}
      ]
      assert found["spec"]["graphs"] == [
        %{
          "name" => "queries",
          "queries" => [
            %{"query" => "some-query", "legend" => "legend", "results" => [%{"timestamp" => "1", "value" => "1"}]}
          ]
        },
        %{
          "name" => "formatted",
          "queries" => [
            %{"query" => "formatted-query", "legend" => "legend-val", "results" => [%{"timestamp" => "1", "value" => "1"}]},
            %{"query" => "formatted-query", "legend" => "legend-val2", "results" => [%{"timestamp" => "1", "value" => "1"}]}
          ]
        }
      ]
    end
  end

  describe "logs" do
    test "it always fails since raw queries are deprecated" do
      reject(Req, :get, 2)

      {:ok, %{errors: [%{message: "logs is deprecated" <> _}]}} = run_query("""
        query { logs(query: "q", limit: 1) { values { value } } }
      """, %{}, %{current_user: admin_user()})
    end
  end

  describe "metric" do
    test "it always fails since raw queries are deprecated" do
      reject(Req, :post, 2)

      {:ok, %{errors: [%{message: "metric is deprecated" <> _}]}} = run_query("""
        query { metric(query: "q") { values { value } } }
      """, %{}, %{current_user: admin_user()})
    end
  end

  describe "logAggregation" do
    test "it can fetch from a logs db" do
      user = insert(:user)
      svc = insert(:service, read_bindings: [%{user_id: user.id}])
      expect(Console.Logs.Provider, :query, fn _ -> {:ok, [log_line("a log")]} end)

      {:ok, %{data: %{"logAggregation" => [line]}}} = run_query("""
        query Logs($serviceId: ID!) {
          logAggregation(serviceId: $serviceId) { timestamp log }
        }
      """, %{"serviceId" => svc.id}, %{current_user: user})

      assert line["log"] == "a log"
    end

    test "it can count buckets per level" do
      user = insert(:user)
      svc = insert(:service, read_bindings: [%{user_id: user.id}])
      expect(Console.Logs.Provider, :aggregate, fn %{levels: [:error, :warn], group_by_level: true, bucket_size: "1m"} ->
        {:ok, [%Console.Logs.AggregationBucket{timestamp: ~U[2026-10-01 00:00:00Z], count: 3, level: :error}]}
      end)

      {:ok, %{data: %{"logAggregationBuckets" => [bucket]}}} = run_query("""
        query Buckets($serviceId: ID!) {
          logAggregationBuckets(
            serviceId: $serviceId,
            levels: [ERROR, WARN],
            aggregation: {bucketSize: "1m", groupByLevel: true}
          ) { timestamp count level }
        }
      """, %{"serviceId" => svc.id}, %{current_user: user})

      assert bucket["count"] == 3
      assert bucket["level"] == "ERROR"
    end

    test "it can fetch logs from an elasticsearch index" do
      user = insert(:user)
      svc = insert(:service, read_bindings: [%{user_id: user.id}])

      # the index gets set up using a mix task before the test is run, so we can index directly
      log_document(svc, "valid log message") |> index_doc()
      log_document(svc, "another valid log message") |> index_doc()
      refresh()

      # Instead of using expect to mock the logs provider, we use the elasticsearch index
      deployment_settings(logging: %{enabled: true, driver: :elastic, elastic: %{
        host: @host,
        index: @index
      }})


      {:ok, %{data: %{"logAggregation" => [first_line, second_line]}}} = run_query("""
        query Logs($serviceId: ID!) {
          logAggregation(serviceId: $serviceId) { timestamp log }
        }
      """, %{"serviceId" => svc.id}, %{current_user: user})

      # reverse chronological order
      assert first_line["log"] == "another valid log message"
      assert second_line["log"] == "valid log message"
    end

    test "it can fetch log aggregations with time buckets from elasticsearch" do
      user = insert(:user)
      svc = insert(:service, read_bindings: [%{user_id: user.id}])

      # Index logs across different time periods for bucketing
      base_time = Timex.now()

      # Create logs at different times to test time bucketing
      Enum.each(1..6, fn i ->
        timestamp = Timex.shift(base_time, minutes: -i * 2) # 2 minute intervals
        doc = %{
          "@timestamp" => timestamp,
          "message" => "log message #{i}",
          "kubernetes" => %{
            "namespace" => svc.namespace
          },
          "cluster" => %{
            "handle" => svc.cluster.handle
          }
        }
        index_doc(doc)
      end)
      refresh()

      deployment_settings(logging: %{enabled: true, driver: :elastic, elastic: %{
        host: @host,
        index: @index
      }})

      # Test the new aggregation functionality
      {:ok, %{data: %{"logAggregationBuckets" => buckets}}} = run_query("""
        query LogAggregationBuckets($serviceId: ID!, $bucketSize: String) {
          logAggregationBuckets(
            serviceId: $serviceId,
            aggregation: { bucketSize: $bucketSize }
          ) {
            timestamp
            count
          }
        }
      """, %{
        "serviceId" => svc.id,
        "bucketSize" => "5m"
      }, %{current_user: user})

      # Verify we got aggregation buckets
      assert is_list(buckets)
      assert length(buckets) > 0

      # Verify each bucket has the expected structure
      Enum.each(buckets, fn bucket ->
        assert Map.has_key?(bucket, "timestamp")
        assert Map.has_key?(bucket, "count")
        assert is_integer(bucket["count"])
        assert bucket["count"] >= 0
      end)

      # Verify total count matches our indexed documents
      total_count = Enum.reduce(buckets, 0, fn bucket, acc ->
        acc + bucket["count"]
      end)
      assert total_count == 6
    end

    test "it will authz" do
      user = insert(:user)
      svc = insert(:service)

      {:ok, %{errors: [_ | _]}} = run_query("""
        query Logs($serviceId: ID!) {
          logAggregation(serviceId: $serviceId) { timestamp log }
        }
      """, %{"serviceId" => svc.id}, %{current_user: user})
    end
  end

  describe "scalingRecommendation" do
    test "it can fetch a vpa to provide recommendations" do
      user = insert(:user)
      expect(Kazan, :run, fn _ -> {:ok, vertical_pod_autoscaler("name")} end)

      {:ok, %{data: %{"scalingRecommendation" => found}}} = run_query("""
        query {
          scalingRecommendation(kind: STATEFULSET, name: "name", namespace: "namespace") {
            metadata { name namespace }
            spec { updatePolicy { updateMode } }
          }
        }
      """, %{}, %{current_user: user})

      assert found["metadata"]["name"] == "name"
      assert found["spec"]["updatePolicy"]["updateMode"] == "Off"
    end
  end

  describe "logLabels" do
    test "it can fetch log labels" do
      user = insert(:user)
      svc = insert(:service, read_bindings: [%{user_id: user.id}])

      # the index gets set up using a mix task before the test is run, so we can index directly
      log_document(svc, "valid log message") |> index_doc()
      log_document(svc, "another valid log message") |> index_doc()
      refresh()

      # Instead of using expect to mock the logs provider, we use the elasticsearch index
      deployment_settings(logging: %{enabled: true, driver: :elastic, elastic: %{
        host: @host,
        index: @index
      }})

      {:ok, %{data: %{"logLabels" => [%{"label" => "test", "count" => 2}]}}} = run_query("""
        query LogLabels($serviceId: ID!, $field: String!) {
          logLabels(serviceId: $serviceId, field: $field) { label count }
        }
      """, %{
        "serviceId" => svc.id,
        "field" => "kubernetes.namespace"
      }, %{current_user: user})
    end
  end

  def dashboard() do
    %Dashboard{
      metadata: %{
        name: "dashboard"
      },
      spec: %Dashboard.Spec{
        name: "dashboard",
        description: "description",
        timeslices: ["10m"],
        labels: [
          %Dashboard.Spec.Labels{name: "label", values: ["value"]},
          %Dashboard.Spec.Labels{name: "other", query: %{query: "label-q", label: "other"}}
        ],
        graphs: [
          %Dashboard.Spec.Graphs{
            name: "queries",
            queries: [
              %Dashboard.Spec.Graphs.Queries{
                query: "some-query",
                legend: "legend"
              }
            ]
          },
          %Dashboard.Spec.Graphs{
            name: "formatted",
            queries: [
              %Dashboard.Spec.Graphs.Queries{
                query: "formatted-query",
                legend_format: "legend-$var"
              }
            ]
          }
        ]
      }
    }
  end
end
