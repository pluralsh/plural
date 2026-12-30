defmodule Console.Schema.Cluster do
  use Console.Schema.Base
  import Console.Deployments.Ecto.Validations
  alias Console.Deployments.{Policies.Rbac, Settings}
  alias Console.Deployments.KubeVersions
  alias Console.Schema.{
    Service,
    ClusterNodePool,
    NamespacedName,
    ClusterProvider,
    PolicyBinding,
    User,
    Tag,
    ProviderCredential,
    ServiceError,
    PrAutomation,
    ClusterRestore,
    ObjectStore,
    Project,
    UpgradeInsight,
    AiInsight,
    ClusterInsightComponent,
    Workbench,
    CloudAddon,
    OperationalLayout,
    ClusterFederation,
    DeprecatedCustomResource,
    NodeStatistic,
    ClusterUpgrade,
    TokenHash,
  }

  defenum Distro, generic: 0, eks: 1, aks: 2, gke: 3, rke: 4, k3s: 5, openshift: 6

  defmodule Kubeconfig do
    use Console.Schema.Base
    alias Console.Schema.NamespacedName

    embedded_schema do
      field :raw, Console.Schema.EncryptedString
      embeds_one :secret_ref, NamespacedName, on_replace: :update
    end

    def changeset(model, attrs \\ %{}) do
      model
      |> cast(attrs, [:raw])
      |> cast_embed(:secret_ref)
    end
  end

  defmodule CloudSettings do
    use Console.Schema.Base

    embedded_schema do
      # just temporary until we know what of these will actually matter
      embeds_one :gcp, Gcp, on_replace: :update do
        field :project, :string
        field :network, :string
        field :region,  :string
      end

      embeds_one :aws, Aws, on_replace: :update do
        field :region, :string
      end

      embeds_one :azure, Azure, on_replace: :update do
        field :location,        :string
        field :subscription_id, :string
        field :resource_group,  :string
        field :network,         :string
      end
    end

    def changeset(model, attrs \\ %{}) do
      cast(model, attrs, [])
      |> cast_embed(:aws, with: &aws_changeset/2)
      |> cast_embed(:gcp, with: &gcp_changeset/2)
      |> cast_embed(:azure, with: &azure_changeset/2)
    end

    def aws_changeset(model, attrs) do
      cast(model, attrs, ~w(region)a)
    end

    def gcp_changeset(model, attrs) do
      cast(model, attrs, ~w(project network region)a)
      |> validate_required(~w(project network region)a)
    end

    def azure_changeset(model, attrs) do
      cast(model, attrs, ~w(location subscription_id resource_group network)a)
      |> validate_required(~w(location resource_group)a)
    end
  end

  defmodule Remediation do
    use Console.Schema.Base
    alias Console.Schema.{ClusterInsightComponent, User, WorkbenchJob}

    # stored ones don't all have an id, which dataloader needs to load the user of anything with a primary key
    @primary_key false
    embedded_schema do
      field :min_priority, ClusterInsightComponent.Priority, default: :high
      field :window,       :integer, default: 21_600
      field :max_jobs,     :integer, default: 3

      belongs_to :user, User

      embeds_one :modes, WorkbenchJob.Modes, on_replace: :update
    end

    def changeset(model, attrs \\ %{}) do
      model
      |> cast(attrs, ~w(min_priority window max_jobs user_id)a)
      |> cast_embed(:modes)
      |> validate_number(:window, greater_than: 0)
      |> validate_number(:max_jobs, greater_than: 0)
    end
  end

  schema "clusters" do
    field :handle,          :string
    field :name,            :string
    field :self,            :boolean, default: false
    field :installed,       :boolean, default: false
    field :protect,         :boolean, default: false
    field :virtual,         :boolean, default: false
    field :distro,          Distro, default: :generic
    field :metadata,        :map
    field :health_score,    :integer
    field :ping_interval,   :integer
    field :disable_ai,      :boolean, default: false
    field :allow_agents,    :boolean

    field :version,         :string
    field :current_version, :string
    field :kubelet_version, :string
    # stored as `sha256:{digest}`, older rows may still hold the plaintext token
    field :deploy_token,    :string
    # only set on a freshly generated token, it is never persisted
    field :plain_deploy_token, :string, virtual: true
    field :write_policy_id, :binary_id
    field :read_policy_id,  :binary_id
    field :deleted_at,      :utc_datetime_usec
    field :pinged_at,       :utc_datetime_usec

    field :openshift_version,  :string
    field :node_count,         :integer
    field :pod_count,          :integer
    field :namespace_count,    :integer
    field :cpu_total,          :float
    field :memory_total,       :float
    field :cpu_util,           :float
    field :memory_util,        :float
    field :availability_zones, {:array, :string}

    field :ai_poll_at, :utc_datetime_usec

    field :distro_changed,  :boolean, default: false, virtual: true
    field :token_readable,  :boolean, default: false, virtual: true
    field :gs_instance,     :map, virtual: true
    field :ignore_limit,    :boolean, default: false, virtual: true
    # set when the cluster is authenticated as a scoped workload, parallel to `User`'s scopes, see `Console.Federation`
    field :scopes,          :any, virtual: true
    field :api,             :any, virtual: true
    field :workload,        :any, virtual: true

    embeds_one :remediation, Remediation, on_replace: :update

    embeds_one :upgrade_plan, UpgradePlan, on_replace: :update do
      boolean_fields [:deprecations, :compatibilities, :incompatibilities, :kubelet_skew]
    end

    embeds_one :resource,       NamespacedName
    embeds_one :kubeconfig,     Kubeconfig, on_replace: :update
    embeds_one :cloud_settings, CloudSettings, on_replace: :update

    belongs_to :provider,        ClusterProvider
    belongs_to :service,         Service
    belongs_to :credential,      ProviderCredential
    belongs_to :object_store,    ObjectStore
    belongs_to :restore,         ClusterRestore
    belongs_to :project,         Project
    belongs_to :insight,         AiInsight, on_replace: :update
    belongs_to :current_upgrade, ClusterUpgrade
    belongs_to :parent_cluster, __MODULE__
    belongs_to :remediation_workbench, Workbench

    has_one :operational_layout, OperationalLayout, on_replace: :update
    has_one :federation, ClusterFederation

    has_many :upgrade_insights, UpgradeInsight
    has_many :cloud_addons, CloudAddon
    has_many :node_pools, ClusterNodePool, on_replace: :delete
    has_many :service_errors, ServiceError, on_replace: :delete
    has_many :services, Service
    has_many :tags, Tag, on_replace: :delete
    has_many :api_deprecations, through: [:services, :api_deprecations]
    has_many :insight_components, ClusterInsightComponent, on_replace: :delete
    has_many :deprecated_custom_resources, DeprecatedCustomResource, on_replace: :delete
    has_many :node_statistics, NodeStatistic, on_replace: :delete

    has_many :pr_automations, PrAutomation, on_replace: :delete
    has_many :read_bindings, PolicyBinding,
      on_replace: :delete,
      foreign_key: :policy_id,
      references: :read_policy_id
    has_many :write_bindings, PolicyBinding,
      on_replace: :delete,
      foreign_key: :policy_id,
      references: :write_policy_id

    timestamps()
  end

  def physical(query \\ __MODULE__) do
    from(c in query, where: is_nil(c.virtual) or not c.virtual)
  end

  def virtual(query \\ __MODULE__) do
    from(c in query, where: c.virtual)
  end

  def healthy?(%__MODULE__{pinged_at: nil}), do: false

  def healthy?(%__MODULE__{ping_interval: interval, pinged_at: pinged}) when is_integer(interval) do
    Timex.now()
    |> Timex.shift(seconds: -interval * 3)
    |> Timex.before?(pinged)
  end

  def healthy?(%__MODULE__{pinged_at: pinged}) do
    Timex.now()
    |> Timex.shift(minutes: -20)
    |> Timex.before?(pinged)
  end

  defp upgrade_plan_fields(), do: __MODULE__.UpgradePlan.__schema__(:fields) -- [:id]

  def search(query \\ __MODULE__, sq) do
    from(c in query, where: ilike(c.name, ^"%#{sq}%") or ilike(c.handle, ^"%#{sq}%"))
  end

  def with_insight_components(query \\ __MODULE__) do
    from(c in query,
      left_join: ic in assoc(c, :insight_components),
      where: not is_nil(ic.id),
      distinct: true
    )
  end

  def with_backups(query \\ __MODULE__, enabled)
  def with_backups(query, true) do
    from(c in query, left_join: o in assoc(c, :object_store), where: not is_nil(o.id))
  end
  def with_backups(query, false) do
    from(c in query, left_join: o in assoc(c, :object_store), where: is_nil(o.id))
  end

  def ignore_ids(query \\ __MODULE__, ids) do
    from(c in query, where: c.id not in ^ids)
  end

  def for_namespace(query \\ __MODULE__, ns) do
    from(c in query,
      left_join: p in assoc(c, :provider),
      left_join: cred in assoc(c, :credential),
      where: (not is_nil(cred.id) and cred.namespace == ^ns) or (is_nil(cred.id) and not is_nil(p.id) and p.namespace == ^ns),
      distinct: true
    )
  end

  def for_name(query \\ __MODULE__, name) do
    from(c in query, where: c.name == ^name)
  end

  def for_flow(query \\ __MODULE__, flow_id) do
    from(c in query,
      join: s in assoc(c, :services),
      where: s.flow_id == ^flow_id,
      distinct: true
    )
  end

  def target(query \\ __MODULE__, %{} = resource) do
    Map.take(resource, ~w(provider_id project_id tags distro mgmt ignore_clusters)a)
    |> Enum.reduce(query, fn
      {:distro, distro}, q when not is_nil(distro) -> for_distro(q, distro)
      {:provider_id, prov_id}, q when is_binary(prov_id) -> for_provider(q, prov_id)
      {:project_id, proj_id}, q when is_binary(proj_id) -> for_project(q, proj_id)
      {:tags, [_ | _] = tags}, q -> for_tags(q, tags)
      {:tags, %{} = tags}, q -> for_tags(q, tags)
      {:ignore_clusters, [_ | _] = ignore_clusters}, q -> ignore_ids(q, ignore_clusters)
      {:mgmt, mgmt}, q when is_boolean(mgmt) -> allow_mgmt(q, mgmt)
      _, q -> q
    end)
  end

  def allow_mgmt(query, false), do: from(c in query, where: not c.self or is_nil(c.self))
  def allow_mgmt(query, _), do: query

  def or_ids(query \\ __MODULE__, ids)
  def or_ids(query, []), do: query
  def or_ids(query, ids) do
    from(c in query, or_where: c.id in ^ids)
  end

  def without_global(query \\ __MODULE__, global_id) do
    owned = Service.for_owner(global_id)
    from(c in query,
      left_join: s in subquery(owned),
        on: s.cluster_id == c.id,
      where: is_nil(s.id),
      distinct: true
    )
  end

  def for_service(query \\ __MODULE__, service_id) do
    from(c in query, where: c.service_id == ^service_id)
  end

  def for_project(query \\ __MODULE__, pid) do
    from(c in query, where: c.project_id == ^pid)
  end

  def for_project_name(query \\ __MODULE__, name) do
    from(c in query,
      join: p in assoc(c, :project),
      where: p.name == ^name
    )
  end

  def for_user(query \\ __MODULE__, user)
  def for_user(query, %User{} = user) do
    Rbac.globally_readable(query, user, fn query, id, groups ->
      sub = Service.for_user(user)
      from(c in query,
        left_join: s in subquery(sub),
          on: s.cluster_id == c.id,
        join: p in assoc(c, :project),
        left_join: b in PolicyBinding,
          on: b.policy_id == c.read_policy_id or b.policy_id == c.write_policy_id
                or b.policy_id == p.read_policy_id or b.policy_id == p.write_policy_id,
        where: b.user_id == ^id or b.group_id in ^groups or not is_nil(s.id),
        distinct: true
      )
    end)
  end
  def for_user(query, _), do: from(c in query, where: false)

  def for_provider(query \\ __MODULE__, provider_id) do
    from(c in query, where: c.provider_id == ^provider_id)
  end

  def for_distro(query \\ __MODULE__, distro) do
    from(c in query, where: c.distro == ^distro)
  end

  def for_parent(query \\ __MODULE__, parent_id) do
    from(c in query, where: c.parent_cluster_id == ^parent_id)
  end

  # the SQL equivalent of healthy?/1, so filters and counts agree with the health shown for each cluster
  defmacrop healthy_ping(pinged_at, ping_interval) do
    quote do
      fragment(
        "coalesce(? > CURRENT_TIMESTAMP - coalesce(? * INTERVAL '3 seconds', INTERVAL '20 minutes'), false)",
        unquote(pinged_at),
        unquote(ping_interval)
      )
    end
  end

  def statistics(query \\ __MODULE__) do
    nested = from(c in __MODULE__, select: %{healthy: healthy_ping(c.pinged_at, c.ping_interval), id: c.id})
    from(c in query,
      join: n in subquery(nested),
        on: n.id == c.id,
      group_by: n.healthy,
      select: %{healthy: n.healthy, count: count(c.id, :distinct)}
    )
  end

  def upgradeable(query \\ __MODULE__) do
    from(c in query,
      where: not is_nil(c.upgrade_plan) and fragment("? = 'true'::jsonb and ? = 'true'::jsonb and ? = 'true'::jsonb",
        c.upgrade_plan["compatibilities"], c.upgrade_plan["kubelet_skew"], c.upgrade_plan["deprecations"])
    )
  end

  def not_upgradeable(query \\ __MODULE__) do
    from(c in query,
      where: is_nil(c.upgrade_plan) or not fragment("? = 'true'::jsonb and ? = 'true'::jsonb and ? = 'true'::jsonb",
        c.upgrade_plan["compatibilities"], c.upgrade_plan["kubelet_skew"], c.upgrade_plan["deprecations"])
    )
  end

  def upgrade_statistics(query \\ __MODULE__) do
    extended = KubeVersions.Table.compliant_versions()
    from(c in query,
      select: %{
        count: count(c.id),
        upgradeable: sum(fragment("CASE WHEN ? = 'true'::jsonb and ? = 'true'::jsonb and ? = 'true'::jsonb THEN 1 ELSE 0 END",
          c.upgrade_plan["compatibilities"], c.upgrade_plan["kubelet_skew"], c.upgrade_plan["deprecations"])),
        latest: sum(fragment("CASE WHEN ? >= ? THEN 1 ELSE 0 END", c.current_version, ^Settings.kube_vsn())),
        compliant: sum(fragment("""
          CASE WHEN ? = 3 and ? >= ? THEN 1
               WHEN ? = 1 and ? >= ? THEN 1
               WHEN ? = 2 and ? >= ? THEN 1
               WHEN ? not in (1, 2, 3) and ? >= ? THEN 1
               ELSE 0
          END
        """, c.distro, c.current_version, ^extended[:gke],
             c.distro, c.current_version, ^extended[:eks],
             c.distro, c.current_version, ^extended[:aks],
             c.distro, c.current_version, ^extended[:gke])),
      }
    )
  end

  def with_version_compliance(query \\ __MODULE__, compliance)
  def with_version_compliance(query, :latest) do
    from(c in query, where: c.current_version >= ^Settings.kube_vsn())
  end

  def with_version_compliance(query, :compliant) do
    extended = KubeVersions.Table.extended_versions()
    from(c in query,
      where: (c.distro == ^:gke and c.current_version >= ^extended[:gke])
        or (c.distro == ^:eks and c.current_version >= ^extended[:eks])
        or (c.distro == ^:aks and c.current_version >= ^extended[:aks])
        or (c.distro not in ^[:gke, :eks, :aks] and c.current_version >= ^extended[:gke]))
  end

  def with_version_compliance(query, :outdated) do
    extended = KubeVersions.Table.extended_versions()
    from(c in query,
      where: (c.distro == ^:gke and c.current_version < ^extended[:gke])
        or (c.distro == ^:eks and c.current_version < ^extended[:eks])
        or (c.distro == ^:aks and c.current_version < ^extended[:aks])
        or (c.distro not in ^[:gke, :eks, :aks] and c.current_version < ^extended[:gke]))
  end

  def for_health_range(query \\ __MODULE__, min, max) do
    from(c in query, where: c.health_score >= ^min and c.health_score <= ^max)
  end

  def stats(query \\ __MODULE__) do
    unhealthy = Timex.now() |> Timex.shift(minutes: -4)
    from(c in query,
      select: %{
        count: count(c.id),
        unhealthy: sum(fragment("CASE WHEN ? < ? THEN 1 ELSE 0 END", c.pinged_at, ^unhealthy))
      }
    )
  end

  def pinged(query \\ __MODULE__) do
    from(c in query, where: not is_nil(c.pinged_at))
  end

  def health(query \\ __MODULE__, health)
  def health(query, true) do
    from(c in query, where: healthy_ping(c.pinged_at, c.ping_interval))
  end

  def health(query, _) do
    from(c in query, where: not healthy_ping(c.pinged_at, c.ping_interval))
  end

  def healthy(query \\ __MODULE__), do: health(query, true)

  # a semi-join, so a cluster with more than one matching tag row is not repeated
  def with_tag(query \\ __MODULE__, name, value) do
    ids =
      from(t in Tag,
        where: t.name == ^name and t.value == ^value and not is_nil(t.cluster_id),
        select: t.cluster_id
      )

    from(c in query, where: c.id in subquery(ids))
  end

  # a semi-join, since joining matched tags would repeat clusters in aggregates like statistics/1
  def with_tag_query(query \\ __MODULE__, tq) do
    ids = Tag.for_query(tq) |> exclude(:select) |> select([t], t.cluster_id)
    from(c in query, where: c.id in subquery(ids))
  end

  def selected_ids(query \\ __MODULE__) do
    from(c in query, select: c.id)
  end

  def for_tags(query \\ __MODULE__, tags) do
    Enum.reduce(tags, query, fn
      %{name: n, value: v}, q -> with_tag(q, n, v)
      {k, v}, q -> with_tag(q, k, v)
    end)
  end

  def ordered(query \\ __MODULE__, order \\ [desc: :self, asc: :name]) do
    from(c in query, order_by: ^order)
  end

  def deleted(query \\ __MODULE__) do
    from(c in query, where: not is_nil(c.deleted_at))
  end

  def ai_enabled(query \\ __MODULE__) do
    from(c in query,

      where: is_nil(c.disable_ai) or not c.disable_ai
    )
  end

  @doc """
  Whether a cluster may run agent workloads (`AgentRuntime`s and `DevboxRunner`s): granted by the cluster's own
  `allow_agents` or its project's.  An unset cluster setting defaults to true only for the management cluster.
  """
  def allow_agents(query \\ __MODULE__, id) do
    from(c in query,
      left_join: p in assoc(c, :project),
      where: c.id == ^id,
      select: coalesce(c.allow_agents, coalesce(c.self, false)) or coalesce(p.allow_agents, false)
    )
  end

  @spec allow_agents?(t) :: boolean
  def allow_agents?(%__MODULE__{allow_agents: allow}) when is_boolean(allow), do: allow
  def allow_agents?(%__MODULE__{self: self}), do: !!self

  def installable(query \\ __MODULE__) do
    from(c in query, where: (not is_nil(c.provider_id) or c.self) and is_nil(c.deleted_at))
  end

  def by_deploy_token(query \\ __MODULE__, token), do: TokenHash.by_token(query, token, :deploy_token)

  def uninstalled(query \\ __MODULE__) do
    from(c in query, where: not c.installed and is_nil(c.pinged_at) and c.self and is_nil(c.deleted_at))
  end

  def installed(query \\ __MODULE__) do
    from(c in query, where: not is_nil(c.pinged_at) and not is_nil(c.current_version))
  end

  def ai_pollable(query \\ __MODULE__) do
    now = DateTime.utc_now()
    from(a in query,
      join: p in assoc(a, :project),
      where: (is_nil(p.disable_insights) or not p.disable_insights) and (is_nil(a.ai_poll_at) or a.ai_poll_at < ^now),
      order_by: [asc: :ai_poll_at]
    )
  end

  def stream(query \\ __MODULE__), do: ordered(query, asc: :id)

  def preloaded(query \\ __MODULE__, preloads \\ [:provider, :credential]), do: from(c in query, preload: ^preloads)

  @valid ~w(provider_id ai_poll_at disable_ai allow_agents remediation_workbench_id distro metadata protect project_id service_id credential_id self version current_version name handle installed ignore_limit)a

  def changeset(model, attrs \\ %{}) do
    model
    |> cast(attrs, @valid)
    |> validate_length(:name, max: 255)
    |> kubernetes_name(:name)
    |> semver(:version)
    |> cast_embed(:kubeconfig)
    |> cast_embed(:resource)
    |> cast_embed(:cloud_settings)
    |> cast_embed(:remediation)
    |> cast_embed(:upgrade_plan, with: &upgrade_plan_cs/2)
    |> cast_assoc(:node_pools)
    |> cast_assoc(:read_bindings)
    |> cast_assoc(:write_bindings)
    |> cast_assoc(:service_errors)
    |> cast_assoc(:tags)
    |> cast_assoc(:insight)
    |> cast_assoc(:operational_layout)
    |> foreign_key_constraint(:project_id)
    |> foreign_key_constraint(:provider_id)
    |> foreign_key_constraint(:credential_id)
    |> foreign_key_constraint(:remediation_workbench_id)
    |> foreign_key_constraint(:id, name: :global_services, match: :prefix, message: "Cannot delete due to existing undeletable services bound to this cluster")
    |> foreign_key_constraint(:id, name: :services, match: :prefix, message: "Cannot delete due to existing undeletable services bound to this cluster")
    |> foreign_key_constraint(:id, name: :stacks, match: :prefix, message: "cannot delete due to stacks referencing this cluster")
    |> unique_constraint(:handle)
    |> unique_constraint([:name, :provider_id, :credential_id])
    |> TokenHash.put_token(:deploy_token, :plain_deploy_token, fn -> "deploy-#{Console.rand_alphanum(50)}" end)
    |> put_new_change(:write_policy_id, &Ecto.UUID.generate/0)
    |> put_new_change(:read_policy_id, &Ecto.UUID.generate/0)
    |> backfill_handle()
    |> validate_vsn()
    |> update_vsn()
    |> validate_required(~w(name handle project_id)a)
  end

  def update_changeset(model, attrs \\ %{}) do
    model
    |> cast(attrs, ~w(version)a)
    |> semver(:version)
    |> cast_assoc(:node_pools)
    |> cast_assoc(:tags)
    |> validate_vsn()
  end

  def ping_changeset(model, attrs \\ %{}) do
    model
    |> cast(
      attrs,
      ~w(pinged_at distro health_score kubelet_version current_version
         installed openshift_version node_count pod_count namespace_count
         cpu_total memory_total cpu_util memory_util availability_zones ping_interval)a
    )
    |> cast_assoc(:insight_components)
    |> cast_assoc(:node_statistics)
    |> change_markers(distro: :distro_changed)
    |> update_vsn()
  end

  def rbac_changeset(model, attrs \\ %{}) do
    model
    |> cast(attrs, [])
    |> cast_assoc(:read_bindings)
    |> cast_assoc(:write_bindings)
  end

  defp upgrade_plan_cs(model, attrs) do
    model
    |> cast(attrs, upgrade_plan_fields())
  end

  defp backfill_handle(cs) do
    case {get_field(cs, :handle), get_field(cs, :name)} do
      {nil, n} -> put_change(cs, :handle, n)
      _ -> cs
    end
  end

  defp validate_vsn(cs) do
    case {get_change(cs, :version), cs.data.version, cs.data.current_version, valid_semver?(cs.data.version)} do
      {vsn, old, current, true} when is_binary(vsn) and is_binary(old) and is_binary(current) and old != current ->
        add_error(cs, :version, "cannot upgrade while an upgrade is still in progress")
      {v, _, prev, _} when is_binary(v) and is_binary(prev) ->
        validate_vsn(cs, v, prev)
      {v, prev, _, _} when is_binary(v) and is_binary(prev) ->
        validate_vsn(cs, v, prev)
      _ -> cs
    end
  end

  defp validate_vsn(cs, v, prev) do
    case next_version?(v, prev) do
      true -> cs
      _ -> add_error(cs, :version, "version #{v} is not one minor vsn or less higher than #{prev}")
    end
  end

  defp update_vsn(cs) do
    with current when is_binary(current) <- get_field(cs, :current_version),
         vsn when is_binary(vsn) <- get_field(cs, :version),
         {:ok, current_parsed} <- Version.parse(clean_version(current)),
         {:ok, vsn} <- Version.parse(minimal_coerce(vsn)),
         :gt <- Version.compare(current_parsed, vsn) do
      put_change(cs, :version, current)
    else
      _ -> cs
    end
  end

  defp valid_semver?(vsn) when is_binary(vsn) do
    case Version.parse(minimal_coerce(vsn)) do
      {:ok, _} -> true
      _ -> false
    end
  end
  defp valid_semver?(_), do: false

  defp minimal_coerce("v" <> vsn), do: vsn
  defp minimal_coerce(vsn), do: vsn

  defimpl Solid.Matcher do
    def match(cluster, ["name"]), do: {:ok, cluster.name}
    def match(cluster, ["handle"]), do: {:ok, cluster.handle}
    def match(%{distro: distro}, ["distro"]) when is_atom(distro) and not is_nil(distro),
      do: {:ok, String.upcase(to_string(distro))}
    def match(cluster, ["distro"]), do: {:ok, cluster.distro}
    def match(cluster, ["version"]), do: {:ok, cluster.version}
    def match(cluster, ["currentVersion"]), do: {:ok, cluster.current_version}
    def match(cluster, ["kubeletVersion"]), do: {:ok, cluster.kubelet_version}
    def match(cluster, ["metadata" | rest]), do: @protocol.match(cluster.metadata, rest)
    def match(%{tags: tags}, ["tags" | rest]), do: @protocol.match(Console.Schema.Tag.as_map(tags), rest)
    def match(_, _), do: {:error, :not_found}
  end
end

defmodule Console.Schema.Cluster.Mini do
  @moduledoc """
  A minified version of a cluster to be used for vector indexing
  """
  alias Console.Schema.{Cluster, CloudAddon}

  @derive Jason.Encoder
  @derive JSON.Encoder
  @derive Torque.Encoder

  @type runtime_service_data :: %{
    name: binary,
    version: binary,
    addon: map | nil,
    addon_version: map | nil
  }

  @type cloud_addon_data :: %{
    name: binary,
    version: binary,
    distro: binary,
    info: map | nil,
    version_info: map | nil
  }

  @type t :: %__MODULE__{
    id: binary,
    name: binary,
    handle: binary,
    distro: binary,
    cluster_url: binary,
    version: binary | nil,
    current_version: binary | nil,
    kubelet_version: binary | nil,
    health_score: integer | nil,
    node_count: integer | nil,
    pod_count: integer | nil,
    namespace_count: integer | nil,
    availability_zones: [binary] | nil,
    runtime_services: [runtime_service_data] | nil,
    cloud_addons: [cloud_addon_data] | nil,
    upgrade_plan: map | nil,
    metadata: map | nil,
    pinged_at: DateTime.t | nil
  }

  defstruct [
    :id,
    :name,
    :handle,
    :distro,
    :cluster_url,
    :version,
    :current_version,
    :kubelet_version,
    :health_score,
    :node_count,
    :pod_count,
    :namespace_count,
    :availability_zones,
    :runtime_services,
    :cloud_addons,
    :upgrade_plan,
    :metadata,
    :pinged_at
  ]

  def new(%Cluster{} = cluster) do
    %__MODULE__{
      id: cluster.id,
      name: cluster.name,
      handle: cluster.handle,
      distro: cluster.distro,
      cluster_url: Console.url("/cd/clusters/#{cluster.id}"),
      version: cluster.version,
      current_version: cluster.current_version,
      kubelet_version: cluster.kubelet_version,
      health_score: cluster.health_score,
      node_count: cluster.node_count,
      pod_count: cluster.pod_count,
      namespace_count: cluster.namespace_count,
      availability_zones: cluster.availability_zones,
      runtime_services: handle_runtime_services(cluster),
      cloud_addons: handle_cloud_addons(cluster),
      upgrade_plan: handle_upgrade_plan(cluster.upgrade_plan),
      metadata: cluster.metadata,
      pinged_at: cluster.pinged_at
    }
  end

  def new(%{} = attrs) do
    %__MODULE__{
      id: attrs["id"],
      name: attrs["name"],
      handle: attrs["handle"],
      distro: attrs["distro"],
      cluster_url: attrs["cluster_url"],
      version: attrs["version"],
      current_version: attrs["current_version"],
      kubelet_version: attrs["kubelet_version"],
      health_score: attrs["health_score"],
      node_count: attrs["node_count"],
      pod_count: attrs["pod_count"],
      namespace_count: attrs["namespace_count"],
      availability_zones: attrs["availability_zones"],
      runtime_services: attrs["runtime_services"],
      cloud_addons: attrs["cloud_addons"],
      upgrade_plan: attrs["upgrade_plan"],
      metadata: attrs["metadata"],
      pinged_at: attrs["pinged_at"]
    }
  end

  defp handle_runtime_services(%Cluster{} = cluster) do
    # Check if runtime_services was manually attached to the struct
    case Map.get(cluster, :runtime_services) do
      [_ | _] = services -> Enum.map(services, &format_runtime_service/1)
      _ -> nil
    end
  end
  defp handle_runtime_services(_), do: nil

  defp handle_cloud_addons(%Cluster{cloud_addons: [_ | _] = addons}) do
    Enum.map(addons, &format_cloud_addon/1)
  end
  defp handle_cloud_addons(_), do: nil

  defp format_cloud_addon(%CloudAddon{} = addon) do
    %{
      name: addon.name,
      version: addon.version,
      distro: addon.distro,
      info: addon.info,
      version_info: addon.version_info
    }
  end
  defp format_cloud_addon(_), do: nil

  defp format_runtime_service(%{name: name, version: version} = svc) do
    %{
      name: name,
      version: version,
      addon: handle_addon(Map.get(svc, :addon)),
      addon_version: handle_addon_version(Map.get(svc, :addon_version))
    }
  end
  defp format_runtime_service(svc) when is_map(svc) do
    %{
      name: Map.get(svc, "name"),
      version: Map.get(svc, "version"),
      addon: handle_addon(Map.get(svc, "addon")),
      addon_version: handle_addon_version(Map.get(svc, "addon_version"))
    }
  end

  defp handle_addon(%{name: name, description: desc, category: cat} = addon) do
    %{
      name: name,
      description: desc,
      category: cat,
      icon: Map.get(addon, :icon),
      readme: Map.get(addon, :readme)
    }
  end
  defp handle_addon(_), do: nil

  defp handle_addon_version(%{version: vsn, requirements: reqs, blocking: blocking} = av) do
    %{
      version: vsn,
      requirements: handle_requirements(reqs),
      blocking: blocking,
      incompatibilities: Map.get(av, :incompatibilities, []),
      deprecations: Map.get(av, :deprecations, [])
    }
  end
  defp handle_addon_version(_), do: nil

  defp handle_requirements([_ | _] = requirements) do
    Enum.map(requirements, fn req ->
      %{
        kubernetes_constraint: Map.get(req, :kubernetes_constraint),
        addon_constraint: Map.get(req, :addon_constraint),
        addon_name: Map.get(req, :addon_name)
      }
    end)
  end
  defp handle_requirements(_), do: []

  defp handle_upgrade_plan(%{deprecations: d, compatibilities: c, incompatibilities: i, kubelet_skew: k}) do
    %{
      deprecations: d,
      compatibilities: c,
      incompatibilities: i,
      kubelet_skew: k
    }
  end
  defp handle_upgrade_plan(_), do: nil
end
