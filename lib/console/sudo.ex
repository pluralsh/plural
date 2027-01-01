defmodule Console.Sudo do
  @moduledoc """
  Sudo mode: a step up re-authentication guarding sensitive mutations: approving and fetching temporary
  credentials (see `Console.Deployments.TemporaryCredentials`), and creating access tokens or federated credentials from a login session (see
  `session_required?/1`).

  A user already logged in restarts the OIDC flow with `prompt=login` and `max_age=0`, which forces their identity
  provider to authenticate them again rather than silently reuse its session.  The callback only succeeds if:

    * the `state` was issued to this same user by `login_url/2` (and is used once),
    * the id token carries the `nonce` issued with it,
    * its email is this user's, and
    * its `auth_time`, which OIDC requires whenever `max_age` is requested, is recent.  A provider that omits it
      fails closed.

  It then mints a short lived jwt of type `sudo`, which the browser sends in the `x-plural-sudo` header next to its
  session.  It is never a login of its own (`Console.Guardian.resource_from_claims/1` refuses it) and only counts for
  the user it was minted for.  Access tokens, federated credentials and agents acting for a user can't finish an
  interactive login at their identity provider, so they can't reach sudo mode.
  """
  alias Console.Schema.User
  alias Console.Services.OAuth

  @header "x-plural-sudo"
  @ttl 10
  # how old a fresh login at the identity provider may be once it reaches us
  @max_auth_age 120
  @skew 30
  @cache_adapter Console.conf(:cache_adapter)

  @type sudo_token :: %{token: binary, expires_at: DateTime.t}

  @spec header() :: binary
  def header(), do: @header

  @doc "Whether sudo mode is available at all, which needs an OIDC login"
  @spec enabled?() :: boolean
  def enabled?(), do: !!Console.conf(:plural_login) and is_binary(OAuth.configuration(:client_id))

  @doc """
  Whether a caller with these jwt claims needs sudo mode to create an access token or federated credential.  A login
  session does, or a script running in its page could trade it for access that outlives it.  Machines can't log in again, so access tokens and any
  other credential don't.

  Not where sudo mode isn't available, or `CONSOLE_DISABLE_ACCESS_TOKEN_SUDO` is set, for an identity provider that can't
  do it (eg never returns `auth_time`).
  """
  @spec session_required?(map | nil) :: boolean
  def session_required?(claims),
    do: Console.Guardian.session?(claims) and enabled?() and Console.conf(:access_token_sudo, true)

  @doc "The identity provider url forcing `user` to log in again"
  @spec login_url(User.t, binary | nil) :: {:ok, binary} | Console.error
  def login_url(%User{} = user, redirect) do
    with :ok <- eligible(user) do
      state = token()
      nonce = token()
      @cache_adapter.put({:sudo, state}, {user.id, nonce}, ttl: :timer.minutes(10))
      {:ok, OAuth.redirect_uri(redirect, %{
        state: state,
        nonce: nonce,
        url_extension: [{"prompt", "login"}, {"max_age", "0"}]
      })}
    end
  end

  @doc "Exchanges the code of a sudo login for a sudo jwt of `user`"
  @spec callback(User.t, map) :: {:ok, sudo_token} | Console.error
  def callback(%User{id: id} = user, %{code: _, state: state} = args) when is_binary(state) do
    with :ok <- eligible(user),
         {:state, {^id, nonce}} <- {:state, take_state(state)},
         {:ok, claims} <- OAuth.retrieve_claims(Map.merge(args, %{nonce: nonce})),
         :ok <- same_user(user, claims),
         :ok <- fresh(claims),
         {:ok, token, %{"exp" => exp}} <- Console.Guardian.encode_and_sign(user, %{}, token_type: Console.Guardian.sudo_typ(), ttl: {@ttl, :minute}) do
      {:ok, %{token: token, expires_at: DateTime.from_unix!(exp)}}
    else
      {:state, _} -> {:error, "this sudo login was not started by you, or has expired"}
      err -> err
    end
  end
  def callback(_, _), do: {:error, "a sudo login needs its state"}

  @doc "Whether `token` is a valid sudo jwt for `user`"
  @spec verify(binary | nil, User.t | nil) :: boolean
  def verify(token, %User{id: id}) when is_binary(token) do
    typ = Console.Guardian.sudo_typ()
    sub = "user:#{id}"
    case Console.Guardian.decode_and_verify(token, %{"typ" => typ}) do
      {:ok, %{"typ" => ^typ, "sub" => ^sub}} -> true
      _ -> false
    end
  end
  def verify(_, _), do: false

  defp eligible(%User{service_account: true}), do: {:error, "service accounts cannot use sudo mode"}
  defp eligible(%User{email: email}) do
    case {email == Console.Services.Users.console_email(), enabled?()} do
      {true, _} -> {:error, "the console's own user cannot use sudo mode"}
      {_, false} -> {:error, "sudo mode needs an OIDC login to be configured"}
      _ -> :ok
    end
  end

  defp take_state(state) do
    case @cache_adapter.get({:sudo, state}) do
      nil -> nil
      val ->
        @cache_adapter.delete({:sudo, state})
        val
    end
  end

  defp same_user(%User{email: email}, %{"email" => claim}) when is_binary(claim) and is_binary(email) do
    case String.downcase(claim) == String.downcase(email) do
      true -> :ok
      false -> {:error, "you must log in again as the same user"}
    end
  end
  defp same_user(_, _), do: {:error, "your identity provider didn't return your email"}

  defp fresh(%{"auth_time" => at}) when is_integer(at) do
    now = System.system_time(:second)
    case at >= now - @max_auth_age and at <= now + @skew do
      true -> :ok
      false -> {:error, "your identity provider didn't make you log in again, sudo mode needs a fresh login"}
    end
  end
  defp fresh(_), do: {:error, "your identity provider didn't report when you logged in (auth_time), so sudo mode can't be verified"}

  defp token(), do: Base.url_encode64(:crypto.strong_rand_bytes(32), padding: false)
end
