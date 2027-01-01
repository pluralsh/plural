defmodule Console.Factory do
  use ExMachina.Ecto, repo: Console.Repo
  alias Console.Schema
  alias Console.Deployments.Settings

  def build_factory do
    %Schema.Build{
      repository: sequence(:repo, &"repo-#{&1}"),
      status: :queued,
      type: :deploy,
      creator: build(:user)
    }
  end

  def command_factory do
    %Schema.Command{
      build: build(:build),
      command: "some command"
    }
  end

  def webhook_factory do
    %Schema.Webhook{
      url: sequence(:webhook, &"https://example.com/#{&1}"),
      type: :piazza,
      health: :healthy
    }
  end

  def user_factory do
    %Schema.User{
      name: "Some User",
      assume_policy_id: Ecto.UUID.generate(),
      email: sequence(:user, &"user-#{&1}@example.com")
    }
  end

  def group_factory do
    %Schema.Group{
      name: sequence(:group, &"group-#{&1}"),
      description: "description"
    }
  end

  def policy_binding_factory do
    %Schema.PolicyBinding{policy_id: Ecto.UUID.generate()}
  end

  def temporary_credential_factory do
    %Schema.TemporaryCredential{
      name: sequence(:temporary_credential, &"jit-#{&1}"),
      group_name: sequence(:temporary_credential_group, &"plrl:jit:group-#{&1}"),
      duration: "30m",
      approvals_required: 1,
      request_policy_id: Ecto.UUID.generate(),
      approve_policy_id: Ecto.UUID.generate()
    }
  end

  def temporary_credential_cluster_factory do
    %Schema.TemporaryCredentialCluster{
      credential: build(:temporary_credential),
      cluster: build(:cluster)
    }
  end

  # like a real request, it snapshots its credential's rules unless told otherwise
  def temporary_credential_request_factory(attrs) do
    cred = Map.get(attrs, :credential) || build(:temporary_credential)

    %Schema.TemporaryCredentialRequest{
      external_id: sequence(:temporary_credential_request, &"external-#{&1}-#{Console.rand_alphanum(20)}"),
      credential: cred,
      user: build(:user),
      cluster: build(:cluster),
      status: :pending,
      group_name: cred.group_name,
      duration: cred.duration,
      approvals_required: cred.approvals_required,
      pending_expires_at: Timex.now() |> Timex.shift(hours: 1)
    }
    |> merge_attributes(attrs)
    |> evaluate_lazy_attributes()
  end

  def temporary_credential_approval_factory do
    %Schema.TemporaryCredentialApproval{
      request: build(:temporary_credential_request),
      user: build(:user),
      decision: :approve
    }
  end

  def group_member_factory do
    %Schema.GroupMember{
      user: build(:user),
      group: build(:group)
    }
  end

  def role_factory do
    %Schema.Role{
      name: sequence(:role, &"role-#{&1}"),
      repositories: ["*"],
      permissions: %{read: true}
    }
  end

  def role_binding_factory do
    %Schema.RoleBinding{
      role: build(:role)
    }
  end

  def invite_factory do
    %Schema.Invite{
      email: sequence(:invite, &"someone-#{&1}@example.com"),
      secure_id: sequence(:invite, &"secure-#{&1}")
    }
  end

  def changelog_factory do
    %Schema.Changelog{
      repo: "repo",
      tool: sequence(:changelog, & "tool-#{&1}"),
      build: build(:build)
    }
  end

  def lock_factory do
    %Schema.Lock{
      holder: Ecto.UUID.generate(),
      name: "dummy",
      expires_at: Timex.now() |> Timex.shift(minutes: 20)
    }
  end

  def audit_factory do
    %Schema.Audit{
      type: :build,
      action: :create,
      repository: "repo",
      actor: build(:user)
    }
  end

  def upgrade_policy_factory do
    %Schema.UpgradePolicy{
      type: :deploy,
      name: sequence(:upgrade_policy, &"upg-#{&1}"),
      target: "repo"
    }
  end

  def alertmanager_incident_factory do
    %Schema.AlertmanagerIncident{incident_id: Ecto.UUID.generate()}
  end

  def runbook_execution_factory do
    %Schema.RunbookExecution{
      name: "runbook",
      namespace: "namespace",
      context: %{dummy: "value"},
      user: build(:user)
    }
  end

  def notification_factory do
    %Schema.Notification{
      title: "title",
      description: "description",
      repository: "repository",
      fingerprint: sequence(:notification, & "notif-#{&1}"),
      annotations: %{},
      labels: %{},
      seen_at: Timex.now()
    }
  end

  def leader_factory do
    %Schema.Leader{
      name: sequence(:leader, & "leader-#{&1}"),
      ref: self(),
      heartbeat: Timex.now()
    }
  end

  def postgres_instance_factory do
    %Schema.PostgresInstance{
      name: sequence(:pg_name, & "pg-#{&1}"),
      uid: Ecto.UUID.generate()
    }
  end

  def cluster_provider_factory do
    %Schema.ClusterProvider{
      name: sequence(:provider_name, & "provider-#{&1}"),
      namespace: sequence(:provider_namespace, & "ns-#{&1}"),
      repository: build(:git_repository),
      write_policy_id: Ecto.UUID.generate(),
      read_policy_id: Ecto.UUID.generate(),
      git: %{ref: "master", folder: "providers"}
    }
  end

  def cluster_factory do
    %Schema.Cluster{
      version: "1.24",
      project: Settings.default_project!(),
      handle: sequence(:cluster_handle, & "handle-#{&1}"),
      provider: build(:cluster_provider),
      write_policy_id: Ecto.UUID.generate(),
      read_policy_id: Ecto.UUID.generate(),
      name: sequence(:cluster_name, & "cluster-#{&1}"),
      deploy_token: sequence(:deploy_token, & "deploy-#{&1}"),
    }
  end

  def cluster_upgrade_factory do
    %Schema.ClusterUpgrade{
      version: "1.25",
      status: :pending,
      cluster: build(:cluster, current_version: "1.24"),
      user: build(:user)
    }
  end

  def cluster_upgrade_step_factory do
    %Schema.ClusterUpgradeStep{
      name: "Upgrade addon",
      prompt: "Upgrade addon prompt",
      status: :pending,
      type: :addon,
      upgrade: build(:cluster_upgrade)
    }
  end

  def git_repository_factory do
    %Schema.GitRepository{
      url: sequence(:git_repo, & "https://github.com/pluralsh/repo-#{&1}.git")
    }
  end

  def service_factory do
    %Schema.Service{
      name: sequence(:service, & "service-#{&1}"),
      namespace: "test",
      version: "0.0.1",
      git: %{ref: "main", folder: "k8s"},
      write_policy_id: Ecto.UUID.generate(),
      read_policy_id: Ecto.UUID.generate(),
      cluster: build(:cluster),
      repository: build(:git_repository),
    }
  end

  def revision_factory do
    %Schema.Revision{
      service: build(:service)
    }
  end

  def service_component_factory do
    %Schema.ServiceComponent{
      group: "networking.k8s.io",
      version: "v1",
      kind: "ingress",
      namespace: "name",
      name: "name",
      synced: true,
      state: :running,
      service: build(:service)
    }
  end

  def service_component_child_factory do
    %Schema.ServiceComponentChild{
      group: "networking.k8s.io",
      version: "v1",
      kind: "ingress",
      namespace: "name",
      name: "name",
      state: :running,
      component: build(:service_component)
    }
  end

  def access_token_factory do
    %Schema.AccessToken{
      token: sequence(:access_token, & "console-#{&1}"),
      user: build(:user)
    }
  end

  def access_token_audit_factory do
    %Schema.AccessTokenAudit{
      token: build(:access_token)
    }
  end

  def deployment_settings_factory do
    %Schema.DeploymentSettings{
      name: "global",
      write_policy_id: Ecto.UUID.generate(),
      read_policy_id: Ecto.UUID.generate(),
      git_policy_id: Ecto.UUID.generate(),
      create_policy_id: Ecto.UUID.generate(),
      artifact_repository: build(:git_repository),
      deployer_repository: build(:git_repository)
    }
  end

  def upgrade_insight_factory do
    %Schema.UpgradeInsight{
      name: sequence(:upgrade_insight, &"insight-#{&1}"),
      version: "1.29",
      status: :passing,
      description: "Test upgrade insight",
      cluster: build(:cluster)
    }
  end

  def api_deprecation_factory do
    %Schema.ApiDeprecation{
      blocking: false,
      component: build(:service_component)
    }
  end

  def global_service_factory do
    %Schema.GlobalService{
      name: sequence(:global_service, & "gs-#{&1}"),
      service: build(:service),
    }
  end

  def deploy_token_factory do
    %Schema.DeployToken{
      token: sequence(:deploy_token, & "deploy-#{&1}"),
      cluster: build(:cluster)
    }
  end

  def cluster_revision_factory do
    %Schema.ClusterRevision{
      cluster: build(:cluster),
      version: "1.23"
    }
  end

  def provider_credential_factory do
    %Schema.ProviderCredential{
      name: sequence(:credential, & "cred-#{&1}"),
      namespace: sequence(:credential_ns, & "plrl-capi-cred-#{&1}"),
      kind: "Secret",
      provider: build(:cluster_provider)
    }
  end

  def pipeline_factory do
    %Schema.Pipeline{
      name: sequence(:pipeline, & "pipeline-#{&1}"),
      project: Settings.default_project!(),
      write_policy_id: Ecto.UUID.generate(),
      read_policy_id: Ecto.UUID.generate()
    }
  end

  def pipeline_stage_factory do
    %Schema.PipelineStage{
      name: sequence(:pipeline_stage, & "stage-#{&1}")
    }
  end

  def pipeline_edge_factory do
    %Schema.PipelineEdge{
      from: build(:pipeline_stage),
      to: build(:pipeline_stage)
    }
  end

  def stage_service_factory do
    %Schema.StageService{
      stage: build(:pipeline_stage),
      service: build(:service),
    }
  end

  def pipeline_promotion_factory do
    %Schema.PipelinePromotion{
      stage: build(:pipeline_stage),
    }
  end

  def promotion_service_factory do
    %Schema.PromotionService{
      promotion: build(:pipeline_promotion),
      service: build(:service),
      revision: build(:revision)
    }
  end

  def promotion_criteria_factory do
    %Schema.PromotionCriteria{
      source: build(:service)
    }
  end

  def pipeline_gate_factory do
    %Schema.PipelineGate{
      state: :pending,
      name: sequence(:gate, & "gate-#{&1}"),
      edge: build(:pipeline_edge),
      type: :approval
    }
  end

  def runtime_service_factory do
    %Schema.RuntimeService{
      name: sequence(:rs_name, & "service-#{&1}"),
      version: "0.0.1",
      cluster: build(:cluster)
    }
  end

  def agent_migration_factory do
    %Schema.AgentMigration{
      ref: "agent-v0.30.3"
    }
  end

  def tag_factory do
    %Schema.Tag{}
  end

  def scope_factory do
    %Schema.AccessToken.Scope{}
  end

  # Only one can be the default, and each test is a single transaction, so a test inserting one waits for any other that did.
  # Insert a default one before anything else that's unique (eg a pull request with a fixed url): two tests doing so in
  # opposite orders wait for each other, and postgres fails one with a deadlock.
  def scm_connection_factory do
    %Schema.ScmConnection{
      type: :github,
      name: sequence(:scm_conn, & "conn-#{&1}"),
      token: sequence(:scm_conn, & "pat-#{&1}")
    }
  end

  def scm_webhook_factory do
    %Schema.ScmWebhook{
      type: :github,
      # name: sequence(:scm_conn, & "conn-#{&1}"),
      external_id: sequence(:scm_webhook, & "webhook-#{&1}"),
      hmac: sequence(:scm_webhook_hmac, & "hook-hmac-#{&1}")
    }
  end

  def pr_automation_factory do
    %Schema.PrAutomation{
      name: sequence(:pr_automation, & "pr-#{&1}"),
      title: "pr title",
      identifier: "some/repo",
      message: "pr message",
      project: Settings.default_project!(),
      write_policy_id: Ecto.UUID.generate(),
      create_policy_id: Ecto.UUID.generate(),
      connection: build(:scm_connection)
    }
  end

  def pull_request_factory do
    %Schema.PullRequest{
      title: "pr title",
      url: sequence(:pull_request, & "https://github.com/some/repo/#{&1}"),
      notifications_policy_id: Ecto.UUID.generate(),
      author: build(:user)
    }
  end

  def service_context_factory do
    %Schema.ServiceContext{
      name: sequence(:svc_context, & "ctx-#{&1}")
    }
  end

  def object_store_factory do
    %Schema.ObjectStore{
      name: sequence(:object_store, & "os-#{&1}")
    }
  end

  def cluster_backup_factory do
    %Schema.ClusterBackup{
      name: sequence(:cb, & "cb-#{&1}"),
      namespace: "velero",
      cluster: build(:cluster)
    }
  end

  def cluster_restore_factory do
    %Schema.ClusterRestore{
      backup: build(:cluster_backup)
    }
  end

  def pipeline_context_factory do
    %Schema.PipelineContext{
      context: %{some: "context"},
      pipeline: build(:pipeline)
    }
  end

  def persona_factory do
    %Schema.Persona{
      name: sequence(:persona, & "persona-#{&1}"),
      bindings_id: Ecto.UUID.generate(),
      configuration: %{
        deployments: %{deployments: true},
        sidebar: %{kubernetes: true}
      }
    }
  end

  def notification_sink_factory do
    %Schema.NotificationSink{
      name: sequence(:sink, & "sink-#{&1}"),
      type: :slack,
      configuration: %{slack: %{url: "https://example.com"}}
    }
  end

  def notification_router_factory do
    %Schema.NotificationRouter{
      name: sequence(:router, & "router-#{&1}"),
      events: ["*"]
    }
  end

  def router_filter_factory do
    %Schema.RouterFilter{
      router: build(:notification_router)
    }
  end

  def router_sink_factory do
    %Schema.RouterSink{
      router: build(:notification_router),
      sink: build(:notification_sink)
    }
  end

  def refresh_token_factory do
    %Schema.RefreshToken{
      user: build(:user),
      token: sequence(:refresh, & "rt-#{&1}")
    }
  end

  def policy_constraint_factory do
    %Schema.PolicyConstraint{
      name: sequence(:constraint, & "constraint-#{&1}"),
      cluster: build(:cluster),
      ref: %{group: "SomeConstraint", name: "some-constraint"}
    }
  end

  def policy_factory do
    %Schema.Policy{
      name: sequence(:policy, & "policy-#{&1}"),
      description: "A test policy",
      policy: "package test",
      project: build(:project)
    }
  end

  def policy_evaluation_factory do
    %Schema.PolicyEvaluation{
      policy_ids: [Ecto.UUID.generate()],
      input: %{"tool" => "test"},
      output: %{"deny" => []}
    }
  end

  def workbench_policy_factory do
    %Schema.WorkbenchPolicy{
      policy: build(:policy),
      workbench: build(:workbench),
      matches: %{regexes: [".*"]}
    }
  end

  def binding_policy_factory do
    %Schema.BindingPolicy{
      policy: build(:policy),
      bind_policy: build(:policy, type: :binding),
      type: :workbench,
      matches: %{workbench: %{regexes: [".*"]}}
    }
  end

  def stack_policy_factory do
    %Schema.StackPolicy{
      policy: build(:policy),
      stack: build(:stack),
      type: :approval
    }
  end

  def constraint_violation_factory do
    %Schema.ConstraintViolation{
      constraint: build(:policy_constraint),
      group: "networking.k8s.io",
      version: "v1",
      kind: "ingress",
      namespace: "name",
      name: "name",
      message: "you messed up"
    }
  end

  def managed_namespace_factory do
    %Schema.ManagedNamespace{
      name: sequence(:mns, &"namespace-#{&1}")
    }
  end

  def namespace_instance_factory do
    %Schema.NamespaceInstance{
      namespace: build(:managed_namespace),
      cluster: build(:cluster),
      service: build(:service)
    }
  end

  def namespace_cluster_factory do
    %Schema.NamespaceCluster{
      namespace: build(:managed_namespace),
      cluster: build(:cluster)
    }
  end

  def pinned_custom_resource_factory do
    %Schema.PinnedCustomResource{
      kind: "ConstraintTemplate",
      group: "gatekeeper.sh",
      version: "v1beta1",
      namespaced: false,
      display_name: "Constraint Templates",
      cluster: build(:cluster)
    }
  end

  def stack_factory do
    %Schema.Stack{
      name: sequence(:stacks, & "stack-#{&1}"),
      status: :queued,
      type: :terraform,
      project: Settings.default_project!(),
      write_policy_id: Ecto.UUID.generate(),
      read_policy_id: Ecto.UUID.generate(),
      git: %{ref: "main", folder: "terraform"},
      repository: build(:git_repository),
      cluster: build(:cluster),
    }
  end

  def stack_run_factory do
    %Schema.StackRun{
      id: Piazza.Ecto.UUID.generate_monotonic(),
      status: :queued,
      type: :terraform,
      dry_run: false,
      git: %{ref: "main", folder: "terraform"},
      repository: build(:git_repository),
      cluster: build(:cluster),
      stack: build(:stack),
    }
  end

  def stack_state_factory do
    %Schema.StackState{
      plan: "some plan"
    }
  end

  def stack_file_factory do
    %Schema.StackFile{
      path: "some/path",
      content: "some content"
    }
  end

  def stack_infracost_resource_factory do
    %Schema.StackInfracostResource{
      resource_scope: "breakdown",
      name: sequence(:infracost_resource, &"aws_instance.web#{&1}"),
      monthly_cost: Decimal.new("10.0")
    }
  end

  def stack_environment_factory do
    %Schema.StackEnvironment{
      name: "foo",
      value: "bar",
      secret: true
    }
  end

  def run_step_factory do
    %Schema.RunStep{
      name: sequence(:run_step, & "step-#{&1}"),
      status: :pending,
      stage: :plan,
      cmd: "terraform",
      args: ["plan"],
      index: 0,
      run: build(:stack_run)
    }
  end

  def run_log_factory do
    %Schema.RunLog{
      logs: "test logs",
      step: build(:run_step)
    }
  end

  def service_template_factory do
    %Schema.ServiceTemplate{
      name: sequence(:service_template, & "tpl-#{&1}")
    }
  end

  def observability_provider_factory do
    %Schema.ObservabilityProvider{
      type: :datadog,
      name: sequence(:obsv_provider, & "obs-#{&1}"),
      credentials: %{datadog: %{api_key: "api", app_key: "app"}}
    }
  end

  def service_dependency_factory do
    %Schema.ServiceDependency{
      name: sequence(:svc_dep, & "service-#{&1}"),
      service: build(:service)
    }
  end

  def observable_metric_factory do
    %Schema.ObservableMetric{
      identifier: sequence(:obsv_metric, & "obs-metric-#{&1}"),
      provider: build(:observability_provider)
    }
  end

  def monitor_factory do
    %Schema.Monitor{
      name: sequence(:monitor, & "monitor-#{&1}"),
      description: "monitor description",
      severity: :low,
      type: :log,
      query: %{log: %{query: "error", bucket_size: "5m"}},
      threshold: %{aggregate: :max, value: 1},
      evaluation_cron: "*/5 * * * *",
      service: build(:service)
    }
  end

  def dashboard_factory do
    %Schema.Dashboard{
      name: sequence(:dashboard, &"dashboard-#{&1}"),
      description: "dashboard description",
      workbench: build(:workbench),
      graphs: [
        %Schema.Dashboard.Graph{
          identifier: "requests",
          title: "Requests",
          type: :timeseries,
          layout: %Schema.Dashboard.Graph.Layout{x: 0, y: 0, w: 2, h: 2},
          datasource: %Schema.Dashboard.Datasource{
            type: :metrics,
            tool: "prometheus_query",
            input: %{query: "up"}
          }
        }
      ]
    }
  end

  def workbench_job_association_factory do
    %Schema.WorkbenchJobAssociation{
      workbench_job: build(:workbench_job),
      dashboard: build(:dashboard)
    }
  end

  def terraform_state_factory do
    %Schema.TerraformState{
      stack: build(:stack)
    }
  end

  def custom_stack_run_factory do
    %Schema.CustomStackRun{
      stack: build(:stack),
      name: sequence(:csr, &"csr-#{&1}"),
      commands: [%{cmd: "echo", args: ["hello world"]}]
    }
  end

  def project_factory do
    %Schema.Project{
      name: sequence(:project, & "project-#{&1}"),
      write_policy_id: Ecto.UUID.generate(),
      read_policy_id: Ecto.UUID.generate(),
    }
  end

  def stack_definition_factory do
    %Schema.StackDefinition{
      name: sequence(:def, & "stack-def-#{&1}"),
      configuration: %{image: "stack/harness", tag: "0.1.0"},
      steps: [%{cmd: "cmd", args: ["arg"], stage: :apply}]
    }
  end

  def stack_cron_factory do
    %Schema.StackCron{
      crontab: "*/5 * * * *",
      stack: build(:stack),
      next_run_at: Timex.now(),
    }
  end

  def helm_repository_factory do
    %Schema.HelmRepository{
      url: sequence(:helm, &"https://helm-#{&1}.repository.io")
    }
  end

  def app_notification_factory do
    %Schema.AppNotification{
      user: build(:user),
      text: "some random notification",
      priority: :low
    }
  end

  def shared_secret_factory do
    %Schema.SharedSecret{
      name: "shared secret",
      handle: sequence(:shared_secret, & "shared-#{&1}"),
      secret: "super secret"
    }
  end

  def observer_factory do
    %Schema.Observer{
      name: sequence(:observer, & "obs-#{&1}"),
      status: :healthy,
      crontab: "*/5 * * * *",
      last_run_at: Timex.now(),
      next_run_at: Timex.now()
    }
  end

  def catalog_factory do
    %Schema.Catalog{
      name: sequence(:catalog, & "catalog-#{&1}"),
      author: "Plural",
      read_policy_id: Ecto.UUID.generate(),
      write_policy_id: Ecto.UUID.generate(),
      create_policy_id: Ecto.UUID.generate(),
      project: Settings.default_project!()
    }
  end

  def ai_insight_factory do
    %Schema.AiInsight{
      text: "some insight",
    }
  end

  def observability_webhook_factory  do
    %Schema.ObservabilityWebhook{
      type: :grafana,
      name: sequence(:obs_hook, & "obs-wh-#{&1}"),
      external_id: sequence(:obs_id, & "obs-wh-id-#{&1}"),
      secret: Ecto.UUID.generate(),
      read_policy_id: Ecto.UUID.generate(),
      write_policy_id: Ecto.UUID.generate()
    }
  end

  def alert_factory do
    %Schema.Alert{
      type: :grafana,
      severity: :low,
      state: :firing,
      title: "blah",
      message: "blah",
      fingerprint: Ecto.UUID.generate(),
      annotations: %{"some" => "annotation"}
    }
  end

  def chat_factory do
    %Schema.Chat{
      role:    :assistant,
      content: "blah",
      seq:     sequence(:chat, & &1),
      thread:  build(:chat_thread)
    }
  end

  def cluster_insight_component_factory do
    %Schema.ClusterInsightComponent{
      group: "cert-manager.io",
      version: "v1",
      kind: "Certficate",
      namespace: "namespace",
      name: "name",
      cluster: build(:cluster)
    }
  end

  def chat_thread_factory do
    %Schema.ChatThread{
      user: build(:user),
      summary: "a chat thread",
    }
  end

  def ai_pin_factory do
    %Schema.AiPin{
      name: "my pin",
      user: build(:user),
      insight: build(:ai_insight)
    }
  end

  def vulnerability_report_factory do
    %Schema.VulnerabilityReport{
      artifact_url: sequence(:artifact_url, & "nginx:latest-#{&1}"),
      cluster: build(:cluster)
    }
  end

  def service_vuln_factory do
    %Schema.ServiceVuln{
      service: build(:service),
      report: build(:vulnerability_report)
    }
  end

  def vulnerability_factory do
    %Schema.Vulnerability{
      report: build(:vulnerability_report)
    }
  end

  def pipeline_context_history_factory do
    %Schema.PipelineContextHistory{
      stage: build(:pipeline_stage),
      context: build(:pipeline_context)
    }
  end

  def cluster_usage_factory do
    %Schema.ClusterUsage{
      cluster: build(:cluster),
      cpu: 100,
      memory: 100,
      cpu_util: 50,
      memory_util: 50
    }
  end

  def cluster_usage_history_factory do
    %Schema.ClusterUsageHistory{
      timestamp: Timex.now(),
      cluster: build(:cluster),
      cpu: 100,
      memory: 100,
      cpu_util: 50,
      memory_util: 50
    }
  end

  def cluster_namespace_usage_factory do
    %Schema.ClusterNamespaceUsage{
      cluster: build(:cluster),
      namespace: sequence(:cnu, & "ns-#{&1}"),
      cpu: 100,
      memory: 100,
      cpu_util: 50,
      memory_util: 50
    }
  end

  def cluster_scaling_recommendation_factory do
    %Schema.ClusterScalingRecommendation{
      cluster: build(:cluster),
      namespace: sequence(:cnu, & "ns-#{&1}"),
      type: :deployment,
      name: "example",
      container: "nginx",
      cpu_request: 100,
      memory_request: 100,
      cpu_recommendation: 50,
      memory_recommendation: 50
    }
  end

  def cluster_audit_log_factory do
    %Schema.ClusterAuditLog{
      method: "GET",
      path: "/api/v1/namespaces",
      actor: build(:user),
      cluster: build(:cluster)
    }
  end

  def bootstrap_token_factory do
    %Schema.BootstrapToken{
      token:   sequence(:bootstrap_token, &"plrl-edge-#{&1}"),
      user:    build(:user),
      project: build(:project)
    }
  end

  def cluster_registration_factory do
    %Schema.ClusterRegistration{
      machine_id: sequence(:machine, & "machine-#{&1}"),
      project: build(:project),
      creator: build(:user)
    }
  end

  def cluster_iso_image_factory do
    %Schema.ClusterISOImage{
      image: sequence(:iso, & "iso:#{&1}"),
      registry: "dkr.plural.sh",
      project: build(:project),
      creator: build(:user)
    }
  end

  def cloud_addon_factory do
    %Schema.CloudAddon{
      cluster: build(:cluster),
      name: "ebs-csi-driver",
      version: "v1.38.1-eksbuild.2",
      distro: :eks
    }
  end

  def operational_layout_factory do
    %Schema.OperationalLayout{
      namespaces: %{cert_manager: "cert-manager", external_dns: "external-dns"}
    }
  end

  def alert_resolution_factory do
    %Schema.AlertResolution{
      alert: build(:alert),
      resolution: "resolved",
    }
  end

  def flow_factory do
    %Schema.Flow{
      name: sequence(:flows, & "flow-#{&1}"),
      project: Settings.default_project!(),
      write_policy_id: Ecto.UUID.generate(),
      read_policy_id: Ecto.UUID.generate(),
    }
  end

  def flow_workbench_factory do
    %Schema.FlowWorkbench{
      flow: build(:flow),
      workbench: build(:workbench)
    }
  end

  def mcp_server_factory do
    %Schema.McpServer{
      name: sequence(:mcp_server, & "flow-#{&1}"),
      url: "http://example.com",
      project: Settings.default_project!(),
      write_policy_id: Ecto.UUID.generate(),
      read_policy_id: Ecto.UUID.generate(),
    }
  end

  def mcp_server_association_factory do
    %Schema.McpServerAssociation{
      flow: build(:flow),
      server: build(:mcp_server)
    }
  end

  def mcp_server_audit_factory do
    %Schema.McpServerAudit{
      tool: "some_tool",
      arguments: %{"my" => "arg"},
      actor: build(:user),
      server: build(:mcp_server)
    }
  end

  def oidc_provider_factory do
    %Schema.OIDCProvider{
      name: sequence(:oidc_provider, & "oidc-#{&1}"),
      client_id: sequence(:oidc_provider, & "oidc-client-#{&1}"),
      client_secret: Ecto.UUID.generate(),
      redirect_uris: ["https://example.com"],
      bindings_id: Ecto.UUID.generate(),
      write_policy_id: Ecto.UUID.generate(),
    }
  end

  def compliance_report_factory do
    %Schema.ComplianceReport{
      name: sequence(:compliance_report, & "compliance-report-#{&1}"),
      sha256: "sha256",
    }
  end

  def knowledge_entity_factory do
    %Schema.KnowledgeEntity{
      name: sequence(:knowledge_entity, & "knowledge-entity-#{&1}"),
      type: "entity type",
      description: "entity description"
    }
  end

  def knowledge_observation_factory do
    %Schema.KnowledgeObservation{
      entity: build(:knowledge_entity),
      observation: "some observation",
    }
  end

  def knowledge_relationship_factory do
    %Schema.KnowledgeRelationship{
      from: build(:knowledge_entity),
      to: build(:knowledge_entity),
      type: "relationship type"
    }
  end

  def preview_environment_template_factory do
    %Schema.PreviewEnvironmentTemplate{
      name: sequence(:preview_environment_template, & "preview-env-template-#{&1}"),
      flow: build(:flow),
      reference_service: build(:service)
    }
  end

  def preview_environment_instance_factory do
    %Schema.PreviewEnvironmentInstance{
      template: build(:preview_environment_template),
      service: build(:service),
      pull_request: build(:pull_request)
    }
  end

  def template_context_factory do
    %Schema.TemplateContext{}
  end

  def compliance_report_generator_factory do
    %Schema.ComplianceReportGenerator{
      name: sequence(:compliance_report_generator, & "compliance-report-generator-#{&1}"),
      format: :csv,
      read_policy_id: Ecto.UUID.generate()
    }
  end

  def cloud_connection_factory do
    %Schema.CloudConnection{
      name: sequence(:cloud_connection, & "cloud-connection-#{&1}"),
      read_policy_id: Ecto.UUID.generate(),
      provider: :aws,
      configuration: %{
        aws: %{
          access_key_id: "access-key-id",
          secret_access_key: "secret-access-key",
          region: "us-east-1"
        }
      }
    }
  end

  def agent_session_factory do
    %Schema.AgentSession{
      thread: build(:chat_thread),
      connection: build(:cloud_connection),
      agent_id: sequence(:agent_id, & "agent-#{&1}")
    }
  end

  def pr_governance_factory do
    %Schema.PrGovernance{
      name: sequence(:pr_governance, & "pr-governance-#{&1}"),
      connection: build(:scm_connection)
    }
  end

  def federated_credential_factory do
    %Schema.FederatedCredential{
      issuer: "https://oidc.plural.sh",
      claims_like: %{"sub" => ".*@example.com"},
      scopes: ["createPullRequest"],
      user: build(:user)
    }
  end

  def sentinel_factory do
    %Schema.Sentinel{
      name: sequence(:sentinel, & "sentinel-#{&1}"),
      project: build(:project)
    }
  end

  def sentinel_run_factory do
    %Schema.SentinelRun{
      sentinel: build(:sentinel)
    }
  end

  def sentinel_run_job_factory do
    %Schema.SentinelRunJob{
      check: "test",
      sentinel_run: build(:sentinel_run),
      cluster: build(:cluster),
      job: %{namespace: "test"}
    }
  end

  def agent_runtime_factory do
    %Schema.AgentRuntime{
      name: sequence(:agent_runtime, & "agent-runtime-#{&1}"),
      create_policy_id: Ecto.UUID.generate(),
      cluster: build(:cluster, allow_agents: true),
      type: :claude
    }
  end

  def agent_runtime_scm_connection_factory do
    %Schema.AgentRuntimeScmConnection{
      runtime: build(:agent_runtime),
      connection: build(:scm_connection),
      position: 0
    }
  end

  def agent_run_factory do
    %Schema.AgentRun{
      runtime: build(:agent_runtime),
      user: build(:user),
      status: :running,
      mode: :write,
      prompt: "hello world",
      repository: "https://github.com/pluralsh/console.git"
    }
  end

  def agent_run_upload_factory do
    %Schema.AgentRunUpload{
      agent_run: build(:agent_run),
      patch: upload("agent.patch"),
      session: upload("agent-session.json"),
      screen_recording: upload("recording.mp4")
    }
  end

  def agent_prompt_factory do
    %Schema.AgentPrompt{
      agent_run: build(:agent_run),
      prompt: "a queued prompt"
    }
  end

  def agent_message_factory do
    %Schema.AgentMessage{
      agent_run: build(:agent_run),
      role: :user,
      message: "hello world"
    }
  end

  def infra_research_factory do
    %Schema.InfraResearch{
      prompt: "Give me a diagram of the grafana deployment",
      user: build(:user)
    }
  end

  def research_association_factory do
    %Schema.ResearchAssociation{
      research: build(:infra_research),
    }
  end

  def agent_run_repository_factory do
    %Schema.AgentRunRepository{
      url: sequence(:agent_run_repository, & "https://github.com/pluralsh/repo-#{&1}.git"),
      last_used_at: Timex.now()
    }
  end

  defp upload(file_name), do: %{file_name: file_name, updated_at: nil}

  def workbench_factory do
    %Schema.Workbench{
      name: sequence(:workbench, & "workbench-#{&1}"),
      description: "A test workbench",
      project: Settings.default_project!(),
      write_policy_id: Ecto.UUID.generate(),
      read_policy_id: Ecto.UUID.generate(),
    }
  end

  def workbench_job_factory do
    %Schema.WorkbenchJob{
      type: :job,
      status: :pending,
      prompt: "test prompt",
      workbench: build(:workbench),
      result: build(:workbench_job_result),
      user: build(:user)
    }
  end

  def workbench_job_result_factory do
    %Schema.WorkbenchJobResult{
      working_theory: "working theory",
      conclusion: "conclusion"
    }
  end

  def workbench_job_activity_factory do
    %Schema.WorkbenchJobActivity{
      status: :pending,
      type: :plan,
      prompt: "test prompt",
      workbench_job: build(:workbench_job)
    }
  end

  def workbench_tool_factory do
    %Schema.WorkbenchTool{
      name: sequence(:workbench_tool, & "workbench_tool_#{&1}"),
      tool: :http,
      project: Settings.default_project!(),
      write_policy_id: Ecto.UUID.generate(),
      read_policy_id: Ecto.UUID.generate(),
    }
  end

  def workbench_function_tool_factory do
    %Schema.WorkbenchTool{
      name: sequence(:workbench_function_tool, & "lambda_tool_#{&1}"),
      tool: :lambda,
      categories: [:function],
      project: Settings.default_project!(),
      cloud_connection: build(:cloud_connection),
      configuration: %{
        lambda: %{
          lambda_arn: "arn:aws:lambda:us-east-1:123456789012:function:plural-workbench-tool",
          description: "Invoke the Plural workbench Lambda function",
          input_schema: %{
            "type" => "object",
            "properties" => %{
              "deployment" => %{"type" => "string"},
              "replicas" => %{"type" => "integer"}
            },
            "required" => ["deployment"]
          }
        }
      },
      write_policy_id: Ecto.UUID.generate(),
      read_policy_id: Ecto.UUID.generate(),
    }
  end

  def workbench_tool_association_factory do
    %Schema.WorkbenchToolAssociation{
      workbench: build(:workbench),
      tool: build(:workbench_tool)
    }
  end

  def workbench_cron_factory do
    %Schema.WorkbenchCron{
      crontab: "*/5 * * * *",
      prompt: "test prompt",
      next_run_at: Timex.now(),
      workbench: build(:workbench),
      user: build(:user)
    }
  end

  def workbench_prompt_factory do
    %Schema.WorkbenchPrompt{
      prompt: "saved prompt text",
      workbench: build(:workbench)
    }
  end

  def attachment_factory do
    %Schema.Attachment{
      filename: "file.txt",
      filetype: "text/plain",
      path: sequence(:attachment_path, &"/_plrl_/uploads/#{&1}/file.txt"),
      size: 10,
      workbench: build(:workbench)
    }
  end

  def queued_prompt_factory do
    %Schema.QueuedPrompt{
      prompt: "queued prompt text",
      dequeable_at: DateTime.utc_now() |> DateTime.truncate(:second),
      workbench_job: build(:workbench_job),
      user: build(:user)
    }
  end

  def workbench_skill_factory do
    %Schema.WorkbenchSkill{
      name: sequence(:workbench_skill_name, &"workbench-skill-#{&1}"),
      description: "saved skill description",
      contents: "saved skill contents",
      workbench: build(:workbench)
    }
  end

  def workbench_knowledge_factory do
    %Schema.WorkbenchKnowledge{
      name: sequence(:workbench_knowledge_name, &"workbench-knowledge-#{&1}"),
      description: "saved knowledge description",
      knowledge: "saved knowledge contents",
      labels: ["docs"],
      usages: 0,
      workbench: build(:workbench)
    }
  end

  def workbench_eval_factory do
    %Schema.WorkbenchEval{
      conclusion_rules: "conclusion rules blob",
      prompt_rules: "prompt rules blob",
      progress_rules: "progress rules blob",
      workbench: build(:workbench)
    }
  end

  def workbench_eval_result_factory do
    eval = build(:workbench_eval)

    %Schema.WorkbenchEvalResult{
      grade: 7,
      feedback: %Schema.WorkbenchEvalResult.Feedback{summary: "eval summary"},
      workbench_eval: eval,
      workbench_job: build(:workbench_job, workbench: eval.workbench)
    }
  end

  def workbench_webhook_factory do
    %Schema.WorkbenchWebhook{
      name: sequence(:workbench_webhook, & "workbench-webhook-#{&1}"),
      workbench: build(:workbench),
      user: build(:user)
    }
  end

  def workbench_chatbot_factory do
    %Schema.WorkbenchChatbot{
      channel: sequence(:workbench_chatbot_channel, &"chat-channel-#{&1}"),
      workbench: build(:workbench),
      chat_connection: build(:chat_connection),
      user: build(:user)
    }
  end

  def deprecated_custom_resource_factory do
    %Schema.DeprecatedCustomResource{
      cluster: build(:cluster),
      group: "networking.k8s.io",
      version: "v1beta1",
      kind: "ingress",
      namespace: "name",
      name: sequence(:deprecated_custom_resource, & "crd-#{&1}"),
      next_version: "v1"
    }
  end

  def upgrade_plan_callout_factory do
    %Schema.UpgradePlanCallout{
      name: sequence(:upgrade_plan_callout, & "upgrade-plan-callout-#{&1}"),
      callouts: [%{addon: "ingress-nginx", template: "template"}],
      context: %{"some" => "context"}
    }
  end

  def custom_compatibility_matrix_factory do
    %Schema.CustomCompatibilityMatrix{
      name: sequence(:custom_compatibility_matrix, & "custom-compatibility-matrix-#{&1}"),
      git_url: "git@github.com:test/test.git",
      release_url: "https://github.com/test/test/releases/tag/v1.0.0",
      versions: [%{version: "1.0.0", chart_version: "1.0.0", kube: ["1.25"]}]
    }
  end

  def chat_connection_factory do
    %Schema.ChatConnection{
      name: sequence(:chat_connection, & "chat-connection-#{&1}"),
      type: :slack,
      read_policy_id: Ecto.UUID.generate(),
      write_policy_id: Ecto.UUID.generate(),
      configuration: %{slack: %{app_token: "token", bot_token: "token", bot_id: "id"}}
    }
  end

  def chatbot_message_factory do
    %Schema.ChatbotMessage{
      message: "chatbot message body",
      channel: "C-test-channel",
      chat_connection: build(:chat_connection),
      workbench_job: build(:workbench_job)
    }
  end

  def issue_factory do
    %Schema.Issue{
      provider: :linear,
      status: :open,
      external_id: sequence(:issue_external_id, & "issue-ext-#{&1}"),
      title: sequence(:issue_title, & "Issue #{&1}"),
      body: "Issue body",
      workbench: build(:workbench)
    }
  end

  def issue_webhook_factory do
    %Schema.IssueWebhook{
      provider: 0,
      name: sequence(:issue_webhook, & "issue-wh-#{&1}"),
      secret: "test-secret-#{Ecto.UUID.generate()}",
      external_id: sequence(:issue_external_id, & "issue-ext-#{&1}"),
      read_policy_id: Ecto.UUID.generate(),
      write_policy_id: Ecto.UUID.generate(),
    }
  end

  def setup_rbac(user, repos \\ ["*"], perms) do
    role = insert(:role, repositories: repos, permissions: Map.new(perms))
    insert(:role_binding, role: role, user: user)
  end

  def admin_user() do
    insert(:user, roles: %{admin: true})
  end

  def bootstrap_user() do
    token = insert(:bootstrap_token)
    %{token.user | bootstrap: token}
  end

  def devbox_factory do
    %Schema.Devbox{
      name: sequence(:devbox, & "devbox-#{&1}"),
      image: "ghcr.io/pluralsh/devbox:latest",
      template_revision: "rev-1",
      status: :ready,
      create_policy_id: Ecto.UUID.generate(),
      cluster: build(:cluster, allow_agents: true),
      agents: [
        %Schema.Devbox.Agent{
          type: :claude,
          default: true,
          probe_status: :ok,
          default_model: "sonnet",
          models: [%Schema.Devbox.Agent.Model{id: "sonnet"}, %Schema.Devbox.Agent.Model{id: "opus"}],
          session_capabilities: %Schema.Devbox.Agent.SessionCapabilities{
            list: true,
            resume: true,
            load: true,
            close: true,
            delete: true,
            fork: true
          }
        }
      ]
    }
  end

  def devbox_scm_connection_factory do
    %Schema.DevboxScmConnection{
      devbox: build(:devbox),
      connection: build(:scm_connection)
    }
  end

  def workbench_devbox_factory do
    %Schema.WorkbenchDevbox{
      workbench: build(:workbench),
      devbox: build(:devbox)
    }
  end

  def devbox_instance_factory do
    %Schema.DevboxInstance{
      name: sequence(:devbox_instance, & "instance-#{&1}"),
      agent: :claude,
      requested_model: "sonnet",
      status: :running,
      workbench: build(:workbench),
      devbox: build(:devbox),
      user: build(:user)
    }
  end

  def devbox_instance_session_factory do
    %Schema.DevboxInstanceSession{
      acp_session_id: sequence(:devbox_session, & "sess-#{&1}"),
      kind: :thread,
      status: :active,
      agent: :claude,
      cwd: "~",
      instance: build(:devbox_instance)
    }
  end

  def devbox_instance_interaction_factory do
    %Schema.DevboxInstanceInteraction{
      external_id: sequence(:devbox_interaction, & "int-#{&1}"),
      kind: :permission,
      state: :pending,
      title: "allow tool call",
      options: [%Schema.DevboxInstanceInteraction.Option{option_id: "allow", name: "Allow", kind: "allow_once"}],
      instance: build(:devbox_instance)
    }
  end

  def agent_credential_factory do
    %Schema.AgentCredential{
      provider: :claude,
      kind: :claude_oauth_token,
      secret: "sk-ant-oat01-" <> String.duplicate("a", 40),
      status: :valid,
      version: 1,
      linked_at: DateTime.utc_now(),
      user: build(:user)
    }
  end

  def devbox_snapshot_factory do
    %Schema.DevboxSnapshot{
      name: sequence(:devbox_snapshot, & "snapshot-#{&1}"),
      status: :ready,
      tag_ref: "registry/devbox@sha256:abc",
      fidelity: :filesystem,
      template_revision: "rev-1",
      workbench: build(:workbench),
      devbox: build(:devbox)
    }
  end

  def bot(name) do
    insert(:user, bot_name: name, roles: %{admin: true})
  end
end
