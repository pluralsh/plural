defmodule Console.Schema.TemporaryCredential do
  @moduledoc """
  A just in time kubernetes credential users can request: the `plrl:jit:*` group a jwt is minted with once enough
  approvers sign off, the clusters it can be used against and for how long.  Operators bind that group with
  kubernetes rbac, which stays inert until a request is fulfilled, see `Console.Deployments.TemporaryCredentials`.
  """
  use Console.Schema.Base
  alias Console.Schema.{PolicyBinding, User, Group, Project, Cluster, Tag, TemporaryCredentialCluster}

  @default_max_duration "1h"
  @group_re ~r/^plrl:jit:[a-zA-Z0-9][a-zA-Z0-9._:-]*$/

  schema "temporary_credentials" do
    field :name,                      :string
    field :description,               :string
    field :group_name,                :string
    field :duration,                  :string
    field :approvals_required,        :integer, default: 1
    field :allow_admin_self_approval, :boolean, default: false
    # whether activating a request needs sudo mode, without it service accounts (eg a CI job) can use the credential too
    field :sudo_required,             :boolean, default: true
    field :request_policy_id,         :binary_id
    field :approve_policy_id,         :binary_id
    field :tags,                      {:map, :string}

    belongs_to :project, Project

    has_many :clusters, TemporaryCredentialCluster,
      on_replace: :delete,
      foreign_key: :credential_id

    has_many :request_bindings, PolicyBinding,
      on_replace: :delete,
      foreign_key: :policy_id,
      references: :request_policy_id

    has_many :approve_bindings, PolicyBinding,
      on_replace: :delete,
      foreign_key: :policy_id,
      references: :approve_policy_id

    timestamps()
  end

  @doc "credentials a user can request or approve, admins see all of them"
  def for_user(query \\ __MODULE__, user)
  def for_user(query, %User{roles: %{admin: true}}), do: query
  def for_user(query, %User{id: id} = user) do
    groups = user_groups(user)
    from(c in query,
      left_join: r in assoc(c, :request_bindings),
      left_join: a in assoc(c, :approve_bindings),
      where: r.user_id == ^id or r.group_id in ^groups or a.user_id == ^id or a.group_id in ^groups,
      distinct: true
    )
  end

  @doc "credentials a user can approve requests of, admins can approve any"
  def approvable(query \\ __MODULE__, user)
  def approvable(query, %User{roles: %{admin: true}}), do: query
  def approvable(query, %User{id: id} = user) do
    groups = user_groups(user)
    from(c in query,
      join: a in assoc(c, :approve_bindings),
      where: a.user_id == ^id or a.group_id in ^groups,
      distinct: true
    )
  end

  @doc "credentials a user can request, admins can request any"
  def requestable(query \\ __MODULE__, user)
  def requestable(query, %User{roles: %{admin: true}}), do: query
  def requestable(query, %User{id: id} = user) do
    groups = user_groups(user)
    from(c in query,
      join: r in assoc(c, :request_bindings),
      where: r.user_id == ^id or r.group_id in ^groups,
      distinct: true
    )
  end

  @doc """
  Credentials that apply to a cluster (its tags must be preloaded), the query form of `matches?/2`: every selector a
  credential sets must match it, and it must set one.
  """
  def for_cluster(query \\ __MODULE__, %Cluster{id: id, project_id: project_id, tags: tags}) do
    tags = Tag.as_map(tags)
    explicit = from(tc in TemporaryCredentialCluster,
      where: tc.credential_id == parent_as(:credential).id,
      select: 1
    )
    chosen = from(tc in explicit, where: tc.cluster_id == ^id)

    from(c in query, as: :credential,
      where: fragment("coalesce(?, '{}'::jsonb) <@ ?::jsonb", c.tags, type(^tags, :map)),
      where: not exists(subquery(explicit)) or exists(subquery(chosen)),
      # an unscoped credential applies nowhere, never everywhere
      where: not is_nil(c.project_id) or fragment("coalesce(?, '{}'::jsonb) <> '{}'::jsonb", c.tags) or exists(subquery(explicit))
    )
    |> for_project(project_id)
  end

  @doc "Whether a credential sets any selector, an unscoped one applies to no cluster"
  @spec scoped?(t) :: boolean
  def scoped?(%__MODULE__{clusters: clusters} = cred) when is_list(clusters),
    do: not is_nil(cred.project_id) or map_size(cred.tags || %{}) > 0 or clusters != []

  defp for_project(query, nil), do: from(c in query, where: is_nil(c.project_id))
  defp for_project(query, id), do: from(c in query, where: is_nil(c.project_id) or c.project_id == ^id)

  @doc """
  Whether a credential applies to a cluster (with tags preloaded).  A credential narrows the clusters it applies to
  with each selector it sets, and must set at least one:

    * `project_id`: only clusters in that project
    * `tags`: only clusters carrying all of those tags
    * `clusters`: only those clusters, within what the other selectors allow
  """
  @spec matches?(t, Cluster.t) :: boolean
  def matches?(%__MODULE__{clusters: clusters} = cred, %Cluster{} = cluster) when is_list(clusters) do
    tags = Tag.as_map(cluster.tags)
    scoped?(cred)
    and (is_nil(cred.project_id) or cred.project_id == cluster.project_id)
    and Enum.all?(cred.tags || %{}, fn {k, v} -> Map.get(tags, k) == v end)
    and (clusters == [] or Enum.any?(clusters, & &1.cluster_id == cluster.id))
  end

  def none(query \\ __MODULE__), do: from(c in query, where: false)

  def search(query \\ __MODULE__, q) do
    from(c in query, where: ilike(c.name, ^"%#{q}%"))
  end

  def selected_ids(query \\ __MODULE__) do
    from(c in query, select: %{id: c.id})
  end

  def ordered(query \\ __MODULE__, order \\ [asc: :name]) do
    from(c in query, order_by: ^order)
  end

  def preloaded(query \\ __MODULE__, preloads \\ [:request_bindings, :approve_bindings, clusters: :cluster]) do
    from(c in query, preload: ^preloads)
  end

  # an elevation never makes anyone a requester or approver of a credential
  defp user_groups(%User{groups: groups}) when is_list(groups), do: Enum.reject(groups, & &1.jit) |> Enum.map(& &1.id)
  defp user_groups(_), do: []

  @doc "The longest a temporary credential's jwt may last, `CONSOLE_JIT_MAX_DURATION`, 1h unless configured"
  @spec max_duration() :: integer
  def max_duration() do
    with dur when is_binary(dur) <- Console.conf(:jit_max_duration),
         {:ok, secs} <- duration_seconds(dur) do
      secs
    else
      _ -> elem(duration_seconds(@default_max_duration), 1)
    end
  end

  @doc "A duration string in seconds"
  @spec duration_seconds(binary) :: {:ok, integer} | :error
  def duration_seconds(dur) when is_binary(dur) do
    case parse_duration(dur) do
      {:ok, d} -> {:ok, seconds(d)}
      _ -> :error
    end
  end
  def duration_seconds(_), do: :error

  @valid ~w(name description group_name duration approvals_required allow_admin_self_approval sudo_required project_id tags)a

  def changeset(model, attrs \\ %{}) do
    model
    |> cast(attrs, @valid)
    |> cast_assoc(:clusters)
    |> cast_assoc(:request_bindings)
    |> cast_assoc(:approve_bindings)
    |> foreign_key_constraint(:project_id)
    |> put_new_change(:request_policy_id, &Ecto.UUID.generate/0)
    |> put_new_change(:approve_policy_id, &Ecto.UUID.generate/0)
    |> validate_required([:name, :group_name, :duration, :approvals_required, :sudo_required])
    |> validate_length(:name, max: 255)
    |> validate_length(:group_name, max: 255)
    |> validate_format(:group_name, @group_re, message: "must be a temporary credential group, named #{Group.jit_prefix()}{name}")
    |> validate_number(:approvals_required, greater_than_or_equal_to: 1, less_than_or_equal_to: 10)
    |> validate_duration()
    |> unique_constraint(:name)
  end

  defp validate_duration(cs) do
    max = max_duration()
    validate_change(cs, :duration, fn :duration, dur ->
      case duration_seconds(dur) do
        {:ok, secs} when secs > 0 and secs <= max -> []
        {:ok, _} -> [duration: "must be positive and at most #{max} seconds (CONSOLE_JIT_MAX_DURATION)"]
        :error -> [duration: "invalid duration, use eg 30m or 1h"]
      end
    end)
  end
end
