defmodule Console.Schema.AccessToken do
  use Console.Schema.Base
  alias Console.Schema.{User, TokenHash}

  schema "access_tokens" do
    # stored as `sha256:{digest}`, older rows may still hold the plaintext token
    field :token,        :string
    # only set on a freshly created token, it is never persisted
    field :plain_token,  :string, virtual: true
    field :last_used_at, :utc_datetime_usec
    field :expires_at,   :utc_datetime_usec

    embeds_many :scopes, Scope, on_replace: :delete do
      field :apis,       {:array, :string}
      field :api,        :string
      field :identifier, :string
      field :ids,        {:array, :string}
    end

    belongs_to :user,    User

    timestamps()
  end

  def select_token(query \\ __MODULE__) do
    from(t in query, select: t.token)
  end

  @doc "Narrows a query for any resource to the ids a token is limited to"
  def for_scoped_ids(query, :all), do: query
  def for_scoped_ids(query, ids) when is_list(ids) do
    ids = Enum.filter(ids, &match?({:ok, _}, Ecto.UUID.cast(&1)))
    from(r in query, where: r.id in ^ids)
  end

  def for_user(query \\ __MODULE__, user_id) do
    from(t in query, where: t.user_id == ^user_id)
  end

  def by_token(query \\ __MODULE__, token), do: TokenHash.by_token(query, token)

  def excluding(query \\ __MODULE__, id) do
    from(t in query, where: t.id != ^id)
  end

  def expired(query \\ __MODULE__) do
    from(t in query, where: t.expires_at < ^Timex.now())
  end

  def unexpired(query \\ __MODULE__) do
    from(t in query, where: is_nil(t.expires_at) or t.expires_at >= ^Timex.now())
  end

  @spec expired?(t) :: boolean
  def expired?(%__MODULE__{expires_at: %DateTime{} = at}), do: Timex.before?(at, Timex.now())
  def expired?(%__MODULE__{}), do: false

  def ordered(query \\ __MODULE__, order \\ [desc: :inserted_at]) do
    from(t in query, order_by: ^order)
  end

  @valid ~w(user_id last_used_at)a

  def changeset(model, attrs \\ %{}) do
    model
    |> cast(attrs, @valid)
    |> foreign_key_constraint(:user_id)
    |> cast_embed(:scopes, with: &scope_changeset/2)
    |> TokenHash.put_token(:token, :plain_token, fn -> "console-#{Console.rand_alphanum(30)}" end)
    |> save_expiry(attrs)
    |> validate_required(~w(user_id token)a)
  end

  def changeset(model, attrs, %User{allowed_scopes: allowed_scopes}) do
    model
    |> changeset(attrs)
    |> validate_allowed_scopes(allowed_scopes)
  end

  def scope_changeset(model, attrs \\ %{}) do
    model
    |> cast(attrs, ~w(api apis ids identifier)a)
  end

  # a token with no scopes, or a scope naming no api (which matches every api, see `Console.Users.AccessTokens`), isn't
  # restricted at all, so neither can be within the service account's allowed scopes
  defp validate_allowed_scopes(changeset, [_ | _] = allowed_scopes) do
    requested = Enum.map(get_field(changeset, :scopes) || [], fn scope -> List.wrap(scope.api) ++ List.wrap(scope.apis) end)

    case requested != [] && Enum.all?(requested, &(&1 != [])) && MapSet.subset?(MapSet.new(List.flatten(requested)), MapSet.new(allowed_scopes)) do
      true -> changeset
      false -> add_error(changeset, :scopes, "must be a subset of the service account's allowed scopes")
    end
  end
  defp validate_allowed_scopes(changeset, _), do: changeset

  defp save_expiry(cs, %{expiry: expiry}) when is_binary(expiry) do
    case Console.convert_duration(expiry) do
      {:ok, expiry} ->
        put_change(cs, :expires_at, Timex.add(Timex.now(), expiry))
      {:error, err} ->
        add_error(cs, :expires_at, err)
    end
  end
  defp save_expiry(cs, _), do: cs
end
