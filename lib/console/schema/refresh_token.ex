defmodule Console.Schema.RefreshToken do
  use Console.Schema.Base
  alias Console.Schema.{User, TokenHash}
  alias Console.Utils.Network

  schema "refresh_tokens" do
    # stored as `sha256:{digest}`, older rows may still hold the plaintext token
    field :token, :string
    # only set on a freshly created token, it is never persisted
    field :plain_token, :string, virtual: true
    field :expires_at, :utc_datetime_usec
    # the id of the first token of the session, which all its replacements share (nil on that first one)
    field :family_id, :binary_id
    # the client this token was first replaced for
    field :replaced_ip, :string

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

  @doc "Expires a token that was just replaced for `ip`.  Using it again before then doesn't buy it any more time"
  def retire(%__MODULE__{expires_at: nil} = model, ip),
    do: change(model, expires_at: replacement_expiry(), replaced_ip: ip)
  def retire(%__MODULE__{} = model, _), do: change(model)

  @doc """
  Whether a replaced token came back from another address than it was replaced for.  The windows of a browser can race to
  replace their token, but do so from one address, so this one was most likely copied.

  Internal addresses tell nothing, they can be those of proxies hiding the client.
  """
  def reused_elsewhere?(%__MODULE__{replaced_ip: prior}, ip) when is_binary(prior) and is_binary(ip) do
    with {:ok, prior} <- parse_public(prior),
         {:ok, ip} <- parse_public(ip) do
      network(prior) != network(ip)
    else
      _ -> false
    end
  end
  def reused_elsewhere?(_, _), do: false

  defp parse_public(ip) do
    with {:ok, addr} <- :inet.parse_address(String.to_charlist(ip)),
         false <- Network.internal?(addr),
      do: {:ok, addr}
  end

  defp network({0, 0, 0, 0, 0, 0xffff, _, _} = mapped), do: :inet.ipv4_mapped_ipv6_address(mapped)
  # a client changes its ipv6 address within its /64 all the time
  defp network({a, b, c, d, _, _, _, _}), do: {a, b, c, d}
  defp network(ip), do: ip

  def family_id(%__MODULE__{family_id: id}) when is_binary(id), do: id
  def family_id(%__MODULE__{id: id}), do: id

  @doc "The token's whole session: the tokens it replaced and those that replaced it"
  def for_family(query \\ __MODULE__, %__MODULE__{user_id: user_id} = token) do
    family = family_id(token)
    from(rt in query, where: rt.user_id == ^user_id and (rt.family_id == ^family or rt.id == ^family))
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
