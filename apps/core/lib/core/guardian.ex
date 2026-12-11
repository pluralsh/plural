defmodule Core.Guardian do
  use Guardian, otp_app: :core
  use Nebulex.Caching
  alias Core.Schema.User
  alias Core.Services.Users

  @ttl :timer.minutes(15)

  def subject_for_token(%User{id: id}, _claims),
    do: {:ok, "user:#{id}"}
  def subject_for_token(_, _), do: {:error, :invalid_argument}

  def resource_from_claims(%{"user" => user}), do: {:ok, user}
  def resource_from_claims(%{"sub" => "user:" <> id} = claims) do
    case fetch_user(id) do
      %User{} = user -> {:ok, user |> externalize(claims) |> scope(claims) |> gate(claims)}
      _ -> {:error, :not_authorized}
    end
  end
  def resource_from_claims(_claims), do: {:error, :not_authorized}

  @decorate cacheable(cache: Core.Cache, key: {:login, id}, opts: [ttl: @ttl], match: &allow/1)
  def fetch_user(id) do
    Users.get_user(id)
    |> Core.Services.Rbac.preload()
  end

  def allow(%User{} = user), do: {true, user}
  def allow(_), do: false

  defp externalize(user, %{"external" => true}), do: %{user | external: true}
  defp externalize(user, _), do: user

  # set by `Api.Plugs.VerifyPersistedToken` for scoped access tokens, and enforced by `GraphQl.Middleware.Authenticated`
  defp scope(user, %{"api_scopes" => [_ | _] = scopes}), do: %{user | scopes: scopes}
  defp scope(user, _), do: user

  # persisted access tokens are minted by an already authenticated user and are headless, so they can't be gated.
  # `Api.Plugs.VerifyPersistedToken` is the only thing that sets the marker, jwts always go through the gate.
  defp gate(user, %{"persisted" => true}), do: user
  defp gate(user, claims), do: %{user | gate: Core.Gate.state(user, claims)}
end
