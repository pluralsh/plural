defmodule Core.Gate do
  @moduledoc """
  Decides what, if anything, a user must do before their session may use the api.  The result is a `t:state/0`:

  * `:verify_email` - a password user has not confirmed their email yet
  * `:setup_mfa` - the user must register an mfa device (password users, or any user of an account enforcing mfa)
  * `:challenge_mfa` - the session authenticated through a provider without completing a second factor, which it must do
  * `:ok` - unrestricted

  Everything is derived from the user and the claims of their session, so it's cheap enough to run on every request.
  Google, github and sso logins are assumed secure and verified, so they're only ever gated by an account that
  enforces mfa.  Service accounts and long lived api tokens are never gated, they can't complete either step.

  Rollout is controlled by the `:auth_gate` config, see `Core.Gate.config/0`.
  """
  alias Core.Schema.{User, Account}

  @type state :: :ok | :verify_email | :setup_mfa | :challenge_mfa

  @doc """
  Resolves the gate for a session.  `claims` are the claims of the session's jwt, `%{}` for any other credential.
  """
  @spec state(User.t, map) :: state
  def state(user, claims \\ %{})
  def state(%User{service_account: true}, _), do: :ok
  def state(%User{} = user, claims) do
    cond do
      verify_email?(user) -> :verify_email
      setup_mfa?(user) -> :setup_mfa
      challenge_mfa?(user, claims) -> :challenge_mfa
      true -> :ok
    end
  end

  @doc "whether a user is required to hold an mfa device, regardless of whether they currently do"
  @spec mfa_required?(User.t) :: boolean
  def mfa_required?(%User{service_account: true}), do: false
  def mfa_required?(%User{} = user), do: account_enforces?(user) or password_mfa_required?(user)

  @doc """
  Whether a session that authenticated through a provider rather than a password must still complete a second factor:
  only when the account enforces mfa, otherwise provider logins are never impacted.
  """
  @spec challenge_session?(User.t) :: boolean
  def challenge_session?(%User{service_account: true}), do: false
  def challenge_session?(%User{mfa_enabled: true} = user),
    do: account_enforces?(Core.Repo.preload(user, [:account]))
  def challenge_session?(_), do: false

  @doc "whether a user must confirm their email before doing anything else"
  @spec verify_email?(User.t) :: boolean
  def verify_email?(%User{login_method: :password, email_confirmed: false, inserted_at: at}),
    do: at_or_after?(at, config()[:verify_email_after])
  def verify_email?(_), do: false

  defp setup_mfa?(%User{mfa_enabled: true}), do: false
  defp setup_mfa?(%User{} = user), do: mfa_required?(user)

  defp challenge_mfa?(%User{mfa_enabled: true}, %{"mfa" => "pending"}), do: true
  defp challenge_mfa?(_, _), do: false

  defp account_enforces?(%User{account: %Account{enforce_mfa: true}}), do: true
  defp account_enforces?(_), do: false

  # new accounts must always register a device, accounts that predate the rollout get until `legacy_mfa_deadline`
  defp password_mfa_required?(%User{login_method: :password, inserted_at: at}) do
    %{verify_email_after: cutoff, legacy_mfa_deadline: deadline} = config()
    case at_or_after?(at, cutoff) do
      true -> true
      false -> is_nil(deadline) or DateTime.compare(DateTime.utc_now(), deadline) != :lt
    end
  end
  defp password_mfa_required?(_), do: false

  defp at_or_after?(_, nil), do: true
  defp at_or_after?(%DateTime{} = at, %DateTime{} = cutoff), do: DateTime.compare(at, cutoff) != :lt
  defp at_or_after?(%NaiveDateTime{} = at, cutoff), do: at_or_after?(DateTime.from_naive!(at, "Etc/UTC"), cutoff)
  defp at_or_after?(_, _), do: true

  @doc """
  The rollout configuration:

  * `verify_email_after` - password users created before this are not forced to verify their email, and are
    considered "legacy" for mfa purposes.  `nil` means everyone is new.
  * `legacy_mfa_deadline` - when legacy password users must have registered a device, `nil` for immediately.
  """
  @spec config() :: %{verify_email_after: DateTime.t | nil, legacy_mfa_deadline: DateTime.t | nil}
  def config() do
    conf = Core.conf(:auth_gate) || []
    %{
      verify_email_after: Keyword.get(conf, :verify_email_after),
      legacy_mfa_deadline: Keyword.get(conf, :legacy_mfa_deadline)
    }
  end
end
