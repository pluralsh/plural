defmodule Console.Schema.Service do
  use Console.Schema.Base
  import Console.Deployments.Ecto.Validations
  alias Console.Deployments.Policies.Rbac
  alias Console.Schema.{
    User,
    Cluster,
    ClusterProvider,
    GitRepository,
    Revision,
    ServiceComponent,
    PolicyBinding,
    GlobalService,
    ServiceError,
    DiffNormalizer,
    Metadata,
    StageService,
    ServiceImport,
    ServiceContextBinding,
    NamespaceInstance,
    ServiceDependency,
    AiInsight,
    ServiceVuln,
    PreviewEnvironmentInstance,
    PreviewEnvironmentTemplate,
    ClusterScalingRecommendation,
    Flow
  }

  defenum Promotion, ignore: 0, proceed: 1, rollback: 2
  defenum Status, stale: 0, synced: 1, healthy: 2, failed: 3, paused: 4
  defenum RendererType, auto: 0, raw: 1, helm: 2, kustomize: 3

  defmodule Git do
    use Console.Schema.Base

    embedded_schema do
      field :ref,    :string
      field :folder, :string
      field :files,  {:array, :string}
    end

    def changeset(model, attrs \\ %{}) do
      model
      |> cast(attrs, ~w(ref folder files)a)
      |> validate_required(~w(ref folder)a)
      |> validate_relative_paths(~w(folder files)a)
    end
  end

  defmodule Helm do
    use Console.Schema.Base
    import Console.Schema.Base, only: [helm_url: 2]
    alias Console.Schema.{NamespacedName, Service.Git}

    embedded_schema do
      # Legacy storage for the values, still written alongside `encrypted_values` (see `Console.Schema.FieldMove`) so
      # older nodes keep reading the right values.  `Piazza.Ecto.EncryptedString` is deliberately retained: swapping this
      # field's type in place would make them read ciphertext as the helm values.  Always read through `values/1`.
      field :values,               Piazza.Ecto.EncryptedString
      field :encrypted_values,     Console.Schema.EncryptedString
      field :chart,                :string
      field :version,              :string
      field :release,              :string
      field :url,                  :string
      field :values_files,         {:array, :string}
      field :repository_id,        :binary_id
      field :ignore_hooks,         :boolean
      field :ignore_crds,          :boolean
      field :lua_script,           :string
      field :lua_file,             :string
      field :lua_folder,           :string

      field :python_script,        :string
      field :python_file,          :string
      field :python_folder,        :string
      field :kustomize_postrender, :string

      embeds_many :set, HelmValue, on_replace: :delete do
        field :name, :string
        # still stored in plaintext, see `values`.  Moving these needs the same new-field treatment
        field :value, Piazza.Ecto.EncryptedString
      end

      embeds_one :git,        Git, on_replace: :update
      embeds_one :repository, NamespacedName, on_replace: :update
    end

    @doc "The helm values for a service, wherever they're stored"
    @spec values(struct | nil) :: binary | nil
    def values(%__MODULE__{encrypted_values: vals}) when is_binary(vals), do: vals
    def values(%__MODULE__{values: vals}), do: vals
    def values(_), do: nil

    @doc "Sets the values in memory, in every field they're written to"
    def put_values(%__MODULE__{} = helm, vals), do: %{helm | values: vals, encrypted_values: vals}

    @doc "whether the raw json of a helm embed still keeps its values in the legacy field"
    def legacy?(%{} = raw) do
      # values that were never copied into the encrypted field
      case {raw["values"], raw["encrypted_values"]} do
        {v, e} when is_binary(v) and v != "" and e in [nil, ""] -> true
        _ -> false
      end
    end
    def legacy?(_), do: false

    @doc "copies legacy values into the encrypted field, without changing what `values/1` returns"
    def migrate(%__MODULE__{} = helm) do
      case values(helm) do
        vals when is_binary(vals) and vals != "" -> %{helm | encrypted_values: vals}
        _ -> helm
      end
    end
    def migrate(other), do: other

    def changeset(model, attrs \\ %{}) do
      attrs = route_values(model, attrs)

      model
      |> cast(attrs, ~w(values encrypted_values ignore_hooks ignore_crds release url chart version repository_id kustomize_postrender values_files lua_script lua_folder lua_file python_script python_folder python_file)a)
      |> cast_embed(:repository)
      |> cast_embed(:set, with: &set_changeset/2)
      |> helm_url(:url)
      |> cast_embed(:git)
      |> validate_change(:values_files, fn :values_files, files ->
        case Enum.member?(files, "values.yaml") do
          true -> [values_files: "explicitly wiring in values.yaml can corrupt helm charts, try a different filename"]
          _ -> []
        end
      end)
      |> ensure_chart()
    end

    defp route_values(%__MODULE__{} = model, attrs),
      do: Console.Schema.FieldMove.route(attrs, :values, :encrypted_values, values(model))
    defp route_values(_, attrs), do: attrs

    def set_changeset(model, attrs \\ %{}) do
      model
      |> cast(attrs, ~w(name value)a)
      |> validate_required(~w(name value)a)
      |> ensure_chart()
    end

    defp ensure_chart(cs) do
      case byte_size(get_field(cs, :url) || "") > 0 || has_flux?(cs) do
        true -> validate_required(cs, ~w(chart version)a)
        _ -> cs
      end
    end

    defp has_flux?(cs) do
      case get_field(cs, :repository) do
        %{namespace: ns, name: n} when is_binary(ns) and is_binary(n) -> true
        _ -> false
      end
    end
  end

  defmodule Source do
    use Console.Schema.Base

    embedded_schema do
      field :path, :string
      field :repository_id, :binary_id

      embeds_one :git, Console.Schema.Service.Git, on_replace: :update
    end

    def changeset(model, attrs \\ %{}) do
      model
      |> cast(attrs, ~w(path repository_id)a)
      |> cast_embed(:git)
    end
  end

  defmodule Renderer do
    use Console.Schema.Base
    alias Console.Schema.Service.RendererType

    embedded_schema do
      field :path, :string
      field :type, RendererType

      embeds_one :helm, HelmMinimal, on_replace: :update do
        field :values,       :map
        field :values_files, :map
        field :release,      :string
        field :ignore_hooks, :boolean
      end
    end

    def changeset(model, attrs \\ %{}) do
      model
      |> cast(attrs, ~w(path type)a)
      |> cast_embed(:helm, with: &helm_changeset/2)
    end

    defp helm_changeset(model, attrs) do
      model
      |> cast(attrs, ~w(values values_files ignore_hooks release)a)
    end
  end

  schema "services" do
    field :name,             :string
    field :component_status, :string
    field :version,          :string
    field :promotion,        Promotion
    field :proceed,          :boolean, default: false
    field :templated,        :boolean, default: true
    field :sha,              :string
    field :namespace,        :string
    field :docs_path,        :string
    field :message,          :string
    field :status,           Status, default: :stale
    field :write_policy_id,  :binary_id
    field :read_policy_id,   :binary_id
    field :deleted_at,       :utc_datetime_usec
    field :protect,          :boolean
    field :dry_run,          :boolean
    field :interval,         :string
    field :agent_id,         :string

    field :ai_poll_at,    :utc_datetime_usec
    field :force_insight, :boolean, default: false

    field :norevise, :boolean, virtual: true, default: false
    field :kick,     :boolean, virtual: true, default: false

    embeds_one :git,  Git,  on_replace: :update
    embeds_one :helm, Helm, on_replace: :update

    embeds_one :sync_config, SyncConfig, on_replace: :update do
      embeds_many :diff_normalizers, DiffNormalizer, on_replace: :delete
      embeds_one :namespace_metadata, Metadata, on_replace: :update
      field :enforce_namespace, :boolean, default: false
      field :create_namespace,  :boolean, default: true
      field :delete_namespace,  :boolean, default: false
      field :require_ownership, :boolean, default: true
    end

    embeds_one :kustomize, Kustomize, on_replace: :update do
      field :path, :string
      field :enable_helm, :boolean, default: false
      field :envsubst, :boolean, default: false
    end

    embeds_one :metadata, Metadata, on_replace: :update do
      field :images, {:array, :string}
      field :fqdns, {:array, :string}
    end

    embeds_many :sources, Source, on_replace: :delete
    embeds_many :renderers, Renderer, on_replace: :delete

    belongs_to :revision,   Revision
    belongs_to :cluster,    Cluster
    belongs_to :repository, GitRepository
    belongs_to :owner,      GlobalService
    belongs_to :insight,    AiInsight, on_replace: :update
    belongs_to :parent,     __MODULE__
    belongs_to :flow,       Flow

    has_one :reference_cluster,  Cluster
    has_one :provider,           ClusterProvider
    has_one :global_service,     GlobalService
    has_one :namespace_instance, NamespaceInstance
    has_one :preview_instance,   PreviewEnvironmentInstance

    has_many :vulns,            ServiceVuln
    has_many :imports,          ServiceImport, on_replace: :delete
    has_many :errors,           ServiceError, on_replace: :delete
    has_many :components,       ServiceComponent, on_replace: :delete_if_exists
    has_many :context_bindings, ServiceContextBinding, on_replace: :delete
    has_many :configuration, through: [:revision, :configuration]
    has_many :preview_templates,       PreviewEnvironmentTemplate, foreign_key: :reference_service_id
    has_many :scaling_recommendations, ClusterScalingRecommendation, foreign_key: :service_id
    has_many :dependencies,            ServiceDependency,
      foreign_key: :service_id,
      on_replace: :delete
    has_many :api_deprecations, through: [:components, :api_deprecations]
    has_many :contexts, through: [:context_bindings, :context]
    has_many :stage_services, StageService
    has_many :read_bindings,  PolicyBinding,
      on_replace: :delete,
      foreign_key: :policy_id,
      references: :read_policy_id
    has_many :write_bindings, PolicyBinding,
      on_replace: :delete,
      foreign_key: :policy_id,
      references: :write_policy_id

    timestamps()
  end

  def conflicting(query \\ __MODULE__, %GlobalService{id: gid} = global) do
    name = GlobalService.svc_name(global)
    from(s in query,
      join: c in ^subquery(Cluster.target(global)),
        on: c.id == s.cluster_id,
      where: s.name == ^name and s.owner_id != ^gid
    )
  end

  def for_flow(query \\ __MODULE__, flow_id) do
    from(s in query, where: s.flow_id == ^flow_id)
  end

  def for_flow_ids(query \\ __MODULE__, ids) do
    from(s in query, where: s.flow_id in ^ids)
  end

  def for_flows(flow_ids) do
    from(s in __MODULE__, where: s.flow_id in subquery(flow_ids))
  end

  def flow_ids(query \\ __MODULE__) do
    from(s in query, select: s.flow_id)
  end

  def count_by_flow_status(query \\ __MODULE__) do
    from(s in query,
      group_by: [s.flow_id, s.status],
      select: {s.flow_id, %{status: s.status, count: count(s.id)}}
    )
  end


  def search(query \\ __MODULE__, sq) do
    from(s in query, where: ilike(s.name, ^"%#{sq}%"))
  end

  def drainable(query \\ __MODULE__) do
    from(s in query, where: s.name != "deploy-operator" and (is_nil(s.protect) or not s.protect))
  end

  def nonsystem(query \\ __MODULE__) do
    from(s in query, where: s.name != "deploy-operator")
  end

  def agent(query \\ __MODULE__) do
    from(s in query, where: s.name == "deploy-operator")
  end

  def errored(query \\ __MODULE__) do
    from(s in query,
      join: e in assoc(s, :errors),
      distinct: true
    )
  end

  def for_project(query \\ __MODULE__, pid) do
    from(s in query,
      join: c in assoc(s, :cluster),
      where: c.project_id == ^pid
    )
  end

  def for_user(query \\ __MODULE__, %User{} = user) do
    Rbac.globally_readable(query, user, fn query, id, groups ->
      from(s in query,
        join: c in assoc(s, :cluster),
        join: p in assoc(c, :project),
        left_join: b in PolicyBinding,
          on: b.policy_id == c.read_policy_id or b.policy_id == c.write_policy_id
                or b.policy_id == s.read_policy_id or b.policy_id == s.write_policy_id
                or b.policy_id == p.read_policy_id or b.policy_id == p.write_policy_id,
        where: b.user_id == ^id or b.group_id in ^groups,
        distinct: true
      )
    end)
  end

  def for_provider(query \\ __MODULE__, provider_id) do
    from(s in query,
      join: c in assoc(s, :cluster),
      where: c.provider_id == ^provider_id
    )
  end

  def for_clusters(query \\ __MODULE__, cluster_ids) do
    from(s in query, where: s.cluster_id in ^cluster_ids)
  end

  def for_cluster(query \\ __MODULE__, cluster_id) do
    from(s in query, where: s.cluster_id == ^cluster_id)
  end

  def for_chart(query \\ __MODULE__, chart) do
    from(s in query, where: fragment("?->>'chart' = ?", s.helm, ^chart))
  end

  def in_k8s_namespace(query \\ __MODULE__, namespace) when is_binary(namespace) do
    from(s in query, where: s.namespace == ^namespace)
  end

  def for_cluster_handle(query \\ __MODULE__, handle) do
    from(s in query,
      join: c in assoc(s, :cluster),
      where: c.handle == ^handle
    )
  end

  def for_names(query \\ __MODULE__, names) do
    from(s in query, where: s.name in ^names)
  end

  def for_owner(query \\ __MODULE__, owner_id) do
    from(s in query, where: s.owner_id == ^owner_id)
  end

  def for_reference(query \\ __MODULE__, ref) do
    from(s in query, where: ilike(s.git["ref"], ^"%#{ref}%"))
  end

  def globalized(query \\ __MODULE__) do
    from(s in query, where: not is_nil(s.owner_id))
  end

  def for_namespace(query \\ __MODULE__, ns_id) do
    from(s in query,
      join: ni in assoc(s, :namespace_instance),
      where: ni.namespace_id == ^ns_id
    )
  end

  def for_agent(query \\ __MODULE__, agent_id) do
    from(s in query,
      where: s.agent_id == ^agent_id
    )
  end

  def for_status(query \\ __MODULE__, status) do
    from(s in query, where: s.status == ^status)
  end

  def for_statuses(query \\ __MODULE__, statuses) do
    vals = Enum.map(statuses, fn s ->
      {:ok, s} = Status.dump(s)
      s
    end)
    from(s in query, where: s.status in ^vals)
  end

  def stable(query \\ __MODULE__) do
    at = Timex.now() |> Timex.shift(minutes: -10)
    from(s in query, where: s.status != :stale or coalesce(s.updated_at, s.inserted_at) <= ^at or s.force_insight)
  end

  def ordered(query \\ __MODULE__, order \\ [asc: :cluster_id, asc: :name]) do
    from(s in query, order_by: ^order)
  end

  def stream(query \\ __MODULE__), do: ordered(query, asc: :id)

  def deleted(query \\ __MODULE__) do
    from(s in query, where: not is_nil(s.deleted_at))
  end

  def statuses(query \\ __MODULE__) do
    from(s in query, group_by: s.status, select: %{status: s.status, count: count(s.id, :distinct)})
  end

  def select(query \\ __MODULE__, fields \\ []) do
    from(s in query, select: ^fields)
  end

  def stats(query \\ __MODULE__) do
    from(s in query,
      left_join: e in assoc(s, :errors),
      select: %{
        unhealthy: count(fragment("CASE WHEN ? or ? = 3 THEN ? ELSE null END", not is_nil(e.id), s.status, s.id), :distinct),
        count: count(s.id, :distinct)
      }
    )
  end

  def ai_pollable(query \\ __MODULE__) do
    now = DateTime.utc_now()
    from(s in query,
      join: c in ^Cluster.health(Cluster, true),
        on: c.id == s.cluster_id and (is_nil(c.disable_ai) or not c.disable_ai),
      join: p in assoc(c, :project),
      where: (is_nil(p.disable_insights) or not p.disable_insights) and (is_nil(s.ai_poll_at) or s.ai_poll_at < ^now),
      order_by: [asc: :ai_poll_at]
    )
  end

  def helm_repos(query \\ __MODULE__) do
    from(s in query,
      where: not is_nil(s.helm["url"]),
      select: s.helm["url"],
      distinct: s.helm["url"]
    )
  end

  def tree(query \\ __MODULE__) do
    recursion_query = from(s in __MODULE__, join: d in "descendants", on: d.id == s.parent_id)
    cte_query = union_all(query, ^recursion_query)

    __MODULE__
    |> recursive_ctes(true)
    |> with_cte("descendants", as: ^cte_query)
    |> join(:inner, [s], d in "descendants", on: s.id == d.id)
    |> distinct(true)
  end

  def preloaded(query \\ __MODULE__, preloads \\ []) do
    from(s in query, preload: ^preloads)
  end

  def docs_path(%__MODULE__{docs_path: p}) when is_binary(p), do: p
  def docs_path(%__MODULE__{git: %{folder: p}}), do: Path.join(p, "docs")

  @valid ~w(name protect interval flow_id parent_id docs_path agent_id component_status templated dry_run interval status version sha cluster_id repository_id namespace owner_id message force_insight ai_poll_at)a
  @immutable ~w(cluster_id)a

  def changeset(model, attrs \\ %{}) do
    model
    |> cast(attrs, @valid)
    |> make_ai_pollable_on_failure()
    |> kubernetes_names([:name, :namespace])
    |> semver(:version)
    |> validate_length(:name, max: 510)
    |> validate_format(:interval, ~r/\d+[mhs]/, message: "interval must be a valid go interval string")
    |> cast_embed(:git)
    |> cast_embed(:helm)
    |> cast_embed(:sync_config, with: &sync_config_changeset/2)
    |> cast_embed(:kustomize, with: &kustomize_changeset/2)
    |> cast_embed(:metadata, with: &metadata_changeset/2)
    |> cast_embed(:sources)
    |> cast_embed(:renderers)
    |> cast_assoc(:components)
    |> cast_assoc(:errors)
    |> cast_assoc(:read_bindings)
    |> cast_assoc(:write_bindings)
    |> cast_assoc(:context_bindings)
    |> cast_assoc(:dependencies)
    |> cast_assoc(:imports)
    |> cast_assoc(:insight)
    |> validate_length(:name, max: 255, message: "name must be less than 255 characters")
    |> foreign_key_constraint(:cluster_id)
    |> foreign_key_constraint(:owner_id)
    |> foreign_key_constraint(:repository_id)
    |> foreign_key_constraint(:flow_id)
    |> foreign_key_constraint(:global_service, name: :global_services, match: :prefix, message: "Cannot delete due to existing global services bound to this cluster")
    |> unique_constraint([:cluster_id, :name], message: "there is already a service with that name for this cluster")
    |> unique_constraint([:cluster_id, :owner_id])
    |> put_new_change(:write_policy_id, &Ecto.UUID.generate/0)
    |> put_new_change(:read_policy_id, &Ecto.UUID.generate/0)
    |> validate_required([:name, :namespace, :version, :cluster_id])
    |> immutable([:agent_id])
  end

  def status_changeset(model, attrs) do
    model
    |> Ecto.Changeset.change(attrs)
    |> make_ai_pollable_on_failure()
  end

  def update_changeset(changeset) do
    Enum.reduce(@immutable, changeset, fn field, cs ->
      case get_change(cs, field) do
        nil -> cs
        _ -> add_error(cs, field, "Field is immutable")
      end
    end)
  end

  def rollback_changeset(model, attrs \\ %{}) do
    model
    |> cast(attrs, ~w(revision_id sha status)a)
    |> cast_embed(:git)
    |> cast_embed(:helm)
    |> cast_embed(:kustomize)
    |> validate_required(~w(revision_id)a)
  end

  defp make_ai_pollable_on_failure(changeset) do
    case get_change(changeset, :status) do
      :failed ->
        put_change(changeset, :ai_poll_at, DateTime.utc_now())

      _ ->
        changeset
    end
  end

  def rbac_changeset(model, attrs \\ %{}) do
    model
    |> cast(attrs, [])
    |> cast_assoc(:read_bindings)
    |> cast_assoc(:write_bindings)
  end

  def sync_config_changeset(model, attrs \\ %{}) do
    model
    |> cast(attrs, ~w(create_namespace enforce_namespace delete_namespace)a)
    |> cast_embed(:namespace_metadata)
    |> cast_embed(:diff_normalizers)
  end

  def kustomize_changeset(model, attrs \\ %{}) do
    model
    |> cast(attrs, ~w(path enable_helm envsubst)a)
    |> validate_required(~w(path)a)
  end

  def metadata_changeset(model, attrs) do
    model
    |> cast(attrs, ~w(images fqdns)a)
  end
end
