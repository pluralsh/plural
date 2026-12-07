defmodule Core.Schema.GroupMember do
  use Piazza.Ecto.Schema
  alias Core.Schema.{Group, User}
  alias Core.Repo

  schema "group_members" do
    belongs_to :group, Group
    belongs_to :user, User

    timestamps()
  end

  def for_group(query \\ __MODULE__, group_id) do
    from(m in query, where: m.group_id == ^group_id)
  end

  def counts(query \\ __MODULE__, group_ids) do
    from(m in query,
      where: m.group_id in ^group_ids,
      group_by: m.group_id,
      select: {m.group_id, count(m.id)}
    )
  end

  def for_user(query \\ __MODULE__, user_id) do
    from(m in query, where: m.user_id == ^user_id)
  end

  def ordered(query \\ __MODULE__, order \\ [asc: :id]) do
    from(m in query, order_by: ^order)
  end

  @doc """
  Memberships whose user is not in the group's account (including users with no account at all)
  """
  def cross_account(query \\ __MODULE__) do
    from(m in query,
      join: g in assoc(m, :group),
      join: u in assoc(m, :user),
      where: is_nil(u.account_id) or u.account_id != g.account_id
    )
  end

  @valid ~w(group_id user_id)a

  def changeset(model, attrs \\ %{}) do
    model
    |> cast(attrs, @valid)
    |> foreign_key_constraint(:group_id)
    |> foreign_key_constraint(:user_id)
    |> unique_constraint(:group_id, name: index_name(:group_members, [:group_id, :user_id]))
    |> validate_required([:group_id, :user_id])
    |> validate_same_account()
  end

  # a user can only be in groups of their own account
  defp validate_same_account(%Ecto.Changeset{valid?: true} = cs) do
    with gid when is_binary(gid) <- get_field(cs, :group_id),
         uid when is_binary(uid) <- get_field(cs, :user_id),
         %Group{account_id: group_account} <- Repo.get(Group, gid),
         %User{account_id: user_account} <- Repo.get(User, uid),
         true <- user_account != group_account do
      add_error(cs, :user_id, "must belong to the same account as the group")
    else
      _ -> cs
    end
  end
  defp validate_same_account(cs), do: cs
end
