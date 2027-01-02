defmodule Console.AI.Tools.Workbench.Infrastructure.ClusterList do
  use Console.AI.Tools.Agent.Base
  alias Console.AI.Tools.Workbench.OutputSchema
  alias Console.AI.Tools.Workbench.Output
  alias Console.Deployments.Clusters
  alias Console.Repo
  alias Console.Schema.{Cluster, User}

  @default_limit 100
  @max_limit 500

  embedded_schema do
    field :user,    :map, virtual: true
    field :q,       :string
    field :project, :string
    field :distro,  Console.Schema.Cluster.Distro
    field :limit,   :integer, default: @default_limit
    field :offset,  :integer, default: 0

    field :max_health_score, :integer

    embeds_many :tags, Tag, on_replace: :delete do
      field :name, :string
      field :value, :string
    end
  end

  @valid ~w(q project distro max_health_score limit offset)a

  def output_schema(_) do
    OutputSchema.list(
      id: :string,
      handle: :string,
      name: :string,
      distro: :string,
      self: :boolean,
      virtual: :boolean,
      installed: :boolean,
      health_score: :integer,
      current_version: :string,
      version: :string,
      upgrade_plan: OutputSchema.object(
        kubernetes_component_compatibilities_satisfied: :boolean,
        cloud_upgrade_insights_satisfied: :boolean,
        no_kubelet_skew: :boolean
      ),
      extended_support: OutputSchema.object(extended: :boolean, extended_from: :string),
      project: OutputSchema.object(id: :string, name: :string),
      tags: OutputSchema.list(name: :string, value: :string)
    )
  end

  def changeset(model, attrs) do
    model
    |> cast(attrs, @valid)
    |> validate_number(:max_health_score, greater_than_or_equal_to: 0, less_than_or_equal_to: 100)
    |> validate_number(:limit, greater_than: 0, less_than_or_equal_to: @max_limit)
    |> validate_number(:offset, greater_than_or_equal_to: 0)
    |> cast_embed(:tags, with: &tag_changeset/2)
  end

  @json_schema Console.priv_file!("tools/workbench/infrastructure/cluster_list.json") |> Jason.decode!()

  def json_schema(_), do: @json_schema
  def name(_), do: "plrl_clusters"
  def description(_), do: "List Kubernetes clusters the current user can read. Returns compact JSON in pages of up to #{@max_limit} clusters; use limit and offset to paginate, or plrl_cluster with a handle or cluster_id for full details."

  def implement(%__MODULE__{
        user: %User{} = user,
        q: q,
        project: project,
        distro: distro,
        tags: tags,
        max_health_score: max_health_score,
        limit: limit,
        offset: offset
      }) do
    Cluster.ordered()
    |> Cluster.for_user(user)
    |> maybe_distro(distro)
    |> maybe_tags(tags)
    |> maybe_project(project)
    |> maybe_max_health_score(max_health_score)
    |> Cluster.preloaded([:tags, :project])
    |> maybe_search(q)
    |> Repo.paginate(limit: limit, offset: offset)
    |> Enum.map(&cluster_brief/1)
    |> Output.json()
  end

  defp maybe_search(query, q) when is_binary(q) and q != "", do: Cluster.search(query, q)
  defp maybe_search(query, _), do: query

  defp maybe_distro(query, nil), do: query
  defp maybe_distro(query, distro), do: Cluster.for_distro(query, distro)

  defp maybe_tags(query, [_ | _ ] = tags), do: Cluster.for_tags(query, tags)
  defp maybe_tags(query, _), do: query

  defp maybe_project(query, name) when is_binary(name) and byte_size(name) > 0,
    do: Cluster.for_project_name(query, name)
  defp maybe_project(query, _), do: query

  defp maybe_max_health_score(query, max) when is_integer(max), do: Cluster.for_health_range(query, 0, max)
  defp maybe_max_health_score(query, _), do: query

  defp cluster_brief(%Cluster{} = c) do
    %{
      id: c.id,
      handle: c.handle,
      name: c.name,
      distro: c.distro,
      self: c.self,
      virtual: c.virtual,
      installed: c.installed,
      health_score: c.health_score,
      current_version: c.current_version,
      version: c.version,
      upgrade_plan: upgrade_plan_brief(c.upgrade_plan),
      extended_support: extended_support_brief(Clusters.extended_support(c)),
      project: c.project && %{id: c.project.id, name: c.project.name},
      tags: Enum.map(c.tags || [], & %{name: &1.name, value: &1.value})
    }
  end

  defp upgrade_plan_brief(nil), do: nil

  defp upgrade_plan_brief(plan) do
    %{
      kubernetes_component_compatibilities_satisfied: plan.compatibilities,
      cloud_upgrade_insights_satisfied: plan.deprecations,
      no_kubelet_skew: plan.kubelet_skew
    }
  end

  defp extended_support_brief(nil), do: nil

  defp extended_support_brief(%{extended: _, extended_from: _} = info) do
    %{extended: info.extended, extended_from: info.extended_from}
  end

  defp tag_changeset(model, attrs) do
    model
    |> cast(attrs, [:name, :value])
    |> validate_required([:name, :value])
  end
end
