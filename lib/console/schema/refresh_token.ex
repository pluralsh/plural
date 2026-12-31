defmodule Console.Schema.RefreshToken do
  use Console.Schema.Base
  alias Console.Schema.{User, TokenHash}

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

  def expired?(%__MODULE__{expires_at: %DateTime{} = at}), do: Timex.before?(at, Timex.now())
  def expired?(_), do: false

  # under the 25 minutes after which the frontend renews its 30 minute jwt, so each of those renewals replaces the token
  @fresh_minutes 20

  @doc """
  Whether a token was only just created, and not replaced since.  Only then can it be used again as is, so page loads
  don't each create one, while a stolen token still expires soon after its session is next renewed.
  """
  def fresh?(%__MODULE__{expires_at: nil, inserted_at: at}),
    do: Timex.after?(at, Timex.shift(Timex.now(), minutes: -@fresh_minutes))
  def fresh?(_), do: false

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
    |> TokenHash.put_token(:token, :plain_token, fn -> Console.rand_alphanum(32) end)
    |> foreign_key_constraint(:user_id)
    |> validate_required(~w(token user_id)a)
  end

  @doc "How long a token lives after it was created, in seconds"
  def max_age(), do: expiry() |> Timex.Duration.to_seconds(truncate: true)

  defp expiry() do
    case Console.conf(:refresh_token_expiry) do
      v when is_binary(v) -> Console.convert_duration!(v)
      _ -> Timex.Duration.from_days(7)
    end
  end
end
