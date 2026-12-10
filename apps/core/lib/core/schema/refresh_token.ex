defmodule Core.Schema.RefreshToken do
  use Piazza.Ecto.Schema
  alias Core.Schema.{User, TokenHash}

  schema "refresh_tokens" do
    # stored as `sha256:{digest}`, older rows may still hold the plaintext token
    field :token, :string
    # only set on a freshly created token, it is never persisted
    field :plain_token, :string, virtual: true
    field :expires_at, :utc_datetime_usec

    belongs_to :user, User

    timestamps()
  end

  def expired(query \\ __MODULE__) do
    expiry = Timex.now() |> Timex.subtract(expiry())
    from(rt in query, where: rt.inserted_at <= ^expiry or (not is_nil(rt.expires_at) and rt.expires_at <= ^Timex.now()))
  end

  def expired?(%__MODULE__{expires_at: %DateTime{} = at} = token) do
    Timex.before?(at, Timex.now()) or age_expired?(token)
  end
  def expired?(%__MODULE__{} = token), do: age_expired?(token)
  def expired?(_), do: true

  defp age_expired?(%__MODULE__{inserted_at: inserted_at}) when not is_nil(inserted_at) do
    cutoff = Timex.now() |> Timex.subtract(expiry())
    Timex.compare(inserted_at, cutoff) != 1
  end
  defp age_expired?(_), do: false

  def replacement_expiry(), do: Timex.now() |> Timex.shift(hours: 2)

  def retire(%__MODULE__{} = model) do
    model
    |> cast(%{}, [])
    |> put_new_change(:expires_at, &replacement_expiry/0)
  end

  def by_token(query \\ __MODULE__, token), do: TokenHash.by_token(query, token)

  def for_user(query \\ __MODULE__, user_id) do
    from(rt in query, where: rt.user_id == ^user_id)
  end

  @valid ~w(user_id expires_at)a

  def changeset(model, attrs \\ %{}) do
    model
    |> cast(attrs, @valid)
    |> put_token()
    |> foreign_key_constraint(:user_id)
    |> validate_required(~w(token user_id)a)
  end

  defp put_token(cs) do
    case get_field(cs, :token) do
      nil ->
        token = Core.random_alphanum(32)
        cs
        |> put_change(:plain_token, token)
        |> put_change(:token, TokenHash.hash(token))
      _ -> cs
    end
  end

  defp expiry() do
    case Core.conf(:refresh_token_expiry) do
      %Timex.Duration{} = d -> d
      days when is_integer(days) -> Timex.Duration.from_days(days)
      _ -> Timex.Duration.from_days(7)
    end
  end
end
