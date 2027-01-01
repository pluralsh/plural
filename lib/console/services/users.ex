defmodule Console.Services.Users do
  use Console.Services.Base
  import Console.Policies.Users, only: [allow: 3]
  use Nebulex.Caching
  require Logger

  alias Console.PubSub
  alias Console.Services.Audits
  alias Console.Schema.{
    User,
    Invite,
    Group,
    GroupMember,
    Role,
    Notification,
    AccessToken,
    BootstrapToken,
    Persona,
    RefreshToken,
    ChatSequence,
    PolicyBinding,
    TokenHash
  }
  alias Console.Repo

  @cache_adapter Console.conf(:cache_adapter)

  @ttl :timer.minutes(30)

  # what someone can set on their own account when accepting an invite, their email comes from the invite itself
  @signup_attrs ~w(name password homepage email_settings signing_private_key)a

  @type error :: Console.error
  @type user_resp :: {:ok, User.t} | error
  @type group_resp :: {:ok, Group.t} | error
  @type role_resp :: {:ok, Role.t} | error
  @type group_member_resp :: {:ok, GroupMember.t} | error
  @type token_resp :: {:ok, AccessToken.t} | error
  @type bootstrap_token_resp :: {:ok, BootstrapToken.t} | error
  @type persona_resp :: {:ok, Persona.t} | error
  @type refresh_token_resp :: {:ok, RefreshToken.t} | error

  @spec get_user(binary) :: User.t | nil
  def get_user(id), do: Repo.get(User, id)

  @spec get_user!(binary) :: User.t
  def get_user!(id), do: Repo.get!(User, id)

  @spec get_persona(binary) :: Persona.t | nil
  def get_persona(id), do: Repo.get(Persona, id)

  @spec get_refresh_token(binary) :: RefreshToken.t | nil
  def get_refresh_token(token) when is_binary(token), do: Repo.one(RefreshToken.by_token(token))
  def get_refresh_token(_), do: nil

  @decorate cacheable(cache: @cache_adapter, key: :console_bot, opts: [ttl: @ttl])
  @console_email "console@plural.sh"

  @doc "The console's own user, which it reaches clusters as through KAS"
  def console(), do: Repo.get_by(User, email: @console_email)

  @spec console_email() :: binary
  def console_email(), do: @console_email

  # caches are keyed by the token's hash, so they never hold a usable credential and can be evicted given only a
  # stored row (which holds the hash, or for legacy rows the plaintext)
  def get_by_token(token) when is_binary(token) do
    Console.Cache.fetch_or_store(Console.Cache, {:access, TokenHash.cache_key(token)}, fn ->
      Repo.one(AccessToken.by_token(token))
      |> Repo.preload([:user])
      |> case do
        %AccessToken{user: %User{} = user, scopes: scopes} = token -> %{user | token: token, scopes: scopes}
        _ -> nil
      end
    end, ttl: @ttl, negative_ttl: :timer.minutes(1))
    |> unexpired()
  end
  def get_by_token(_), do: nil

  # checked on every read rather than in the query, a cached token can expire before its cache entry does
  defp unexpired(%User{token: %AccessToken{} = token} = user) do
    case AccessToken.expired?(token) do
      true -> nil
      false -> user
    end
  end
  defp unexpired(user), do: user

  def get_by_bootstrap_token(token) when is_binary(token) do
    Console.Cache.fetch_or_store(Console.Cache, {:bootstrap, TokenHash.cache_key(token)}, fn ->
      Repo.one(BootstrapToken.by_token(token))
      |> Repo.preload([:user])
      |> case do
        %BootstrapToken{user: %User{} = user} = token -> %{user | bootstrap: token}
        _ -> nil
      end
    end, ttl: @ttl, negative_ttl: :timer.minutes(1))
  end
  def get_by_bootstrap_token(_), do: nil

  def get_user_by_email(email), do: Repo.get_by(User, email: email)

  def get_user_by_email!(email), do: Repo.get_by!(User, email: email)

  @decorate cacheable(cache: @cache_adapter, key: {:user_by_email, email}, opts: [ttl: @ttl])
  def cached_user_by_email!(email), do: get_user_by_email!(email)

  @spec get_group!(binary) :: Group.t
  def get_group!(id), do: Repo.get!(Group, id)

  def get_group_by_name(name), do: Repo.get_by(Group, name: name)

  def get_group_by_name!(name), do: Repo.get_by!(Group, name: name)

  @spec get_role!(binary) :: Role.t
  def get_role!(id), do: Repo.get!(Role, id)

  @spec get_group_member!(binary, binary) :: GroupMember.t
  def get_group_member!(group_id, user_id),
    do: Repo.get_by!(GroupMember, user_id: user_id, group_id: group_id)

  @spec get_group_member(binary, binary) :: GroupMember.t
  def get_group_member(group_id, user_id),
    do: Repo.get_by(GroupMember, user_id: user_id, group_id: group_id)

  @spec get_bot!(binary) :: User.t
  def get_bot!(name), do: Repo.get_by!(User, bot_name: name)

  @spec admin_bot() :: User.t
  def admin_bot(), do: %{get_bot!("console") | roles: %{admin: true}}

  @spec get_invite(binary) :: Invite.t | nil
  def get_invite(secure_id), do: Repo.get_by(Invite, secure_id: secure_id)

  @spec get_invite!(binary) :: Invite.t
  def get_invite!(secure_id), do: Repo.get_by!(Invite, secure_id: secure_id)

  def user_by_emails(emails) do
    User.with_emails(emails)
    |> Repo.all()
  end

  def group_by_names(names) do
    Group.with_names(names)
    |> Repo.all()
  end

  @doc """
  Resolves `user_email`/`group_name` binding attributes to policy bindings, reusing the ids of `existing` bindings
  for the same user or group so they update in place.  Unknown users and groups are dropped.
  """
  @spec stabilize_bindings([map], [PolicyBinding.t] | nil) :: [map]
  def stabilize_bindings(bindings, existing) do
    by_name = Map.new(existing || [], & {&1.group_id || &1.user_id, &1.id})
    emails  = Enum.map(bindings, & &1[:user_email]) |> Enum.filter(& &1)
    groups  = Enum.map(bindings, & &1[:group_name]) |> Enum.filter(& &1)
    users_groups = user_by_emails(emails)
                   |> Map.new(& {&1.email, &1})
    users_groups = group_by_names(groups)
                   |> Enum.map(& {&1.name, &1})
                   |> Enum.into(users_groups)

    Enum.map(bindings, fn binding ->
      case Map.get(users_groups, binding[:user_email] || binding[:group_name]) do
        %User{id: id} -> %{user_id: id, id: by_name[id]}
        %Group{id: id} -> %{group_id: id, id: by_name[id]}
        _ -> nil
      end
    end)
    |> Enum.filter(& &1)
  end

  @spec unread_notifications(User.t) :: integer
  def unread_notifications(%User{} = user) do
    Notification.unread(user)
    |> Console.Repo.aggregate(:count)
  end

  @spec create_invite(map) :: {:ok, Invite.t} | {:error, term}
  def create_invite(attrs) do
    %Invite{}
    |> Invite.changeset(attrs)
    |> Repo.insert()
  end

  @spec update_user(map, User.t) :: user_resp
  def update_user(attrs, %User{} = user) do
    user
    |> User.changeset(attrs)
    |> allow(user, :update)
    |> when_ok(:update)
  end

  def update_user(attrs, user_id, %User{} = user) do
    get_user!(user_id)
    |> User.changeset(attrs)
    |> allow(user, :update)
    |> when_ok(:update)
  end

  def upsert_user(%{email: email} = attrs, %User{} = user) when is_binary(email) do
    case get_user_by_email(email) do
      %User{id: id} -> update_user(attrs, id, user)
      nil -> create_user(attrs)
    end
  end
  def upsert_user(_, _), do: {:error, "email is required to upsert"}

  @spec create_user(map) :: user_resp
  def create_user(attrs) do
    start_transaction()
    |> add_operation(:user, fn _ ->
      %User{}
      |> User.changeset(attrs)
      |> Repo.insert()
    end)
    |> add_refresh_token()
    |> execute(extract: :hydrated)
    |> notify(:create)
  end

  @spec delete_user(binary, User.t) :: user_resp
  def delete_user(id, %User{id: id}), do: {:error, "you cannot delete yourself"}
  def delete_user(id, %User{}) do
    case get_user(id) do
      %User{bot_name: "console"} -> {:error, "cannot delete the console user"}
      nil -> {:error, "not found"}
      user -> {:ok, user}
    end
    |> when_ok(:delete)
  end

  @spec bootstrap_user(map) :: user_resp
  def bootstrap_user(attrs) do
    Map.new(attrs, fn {k, v} -> {String.downcase(k), v} end)
    |> bootstrap_user_impl()
  end

  def bootstrap_user_impl(%{"email" => email} = attrs) when is_binary(email) do
    email = sanitize_email(email)

    # an identity provider vouching for the console's own user, or a lookalike of it, doesn't sign anyone in as it
    case String.downcase(email) do
      @console_email -> {:error, "the console's own user can't sign in"}
      _ -> do_bootstrap_user(email, attrs)
    end
  end

  def bootstrap_user_impl(%{"emails" => [email | _]} = attrs) do
    Map.put(attrs, "email", email)
    |> bootstrap_user()
  end

  def bootstrap_user_impl(%{"sub" => sub} = attrs) do
    case Console.conf(:service_account_domain) do
      domain when is_binary(domain) and byte_size(domain) > 0 ->
        Map.put(attrs, "email", "#{to_email(sub)}@#{domain}")
        |> bootstrap_user_impl()
      _ ->
        {:error, "Failed to bootstrap user, missing email claim in OIDC id token"}
    end
  end

  def bootstrap_user_impl(_), do: {:error, "Failed to bootstrap user, email and sub claims are required in OIDC id token"}

  defp do_bootstrap_user(email, attrs) do
    attrs = token_attrs(attrs)
            |> clean_profile()
            |> Map.put("email", email)

    groups = group_attrs(attrs)

    start_transaction()
    |> add_operation(:user, fn _ ->
      case get_user_by_email(email) do
        %User{} = u -> User.changeset(u, attrs) |> Repo.update()
        _ -> create_user(attrs)
      end
    end)
    |> hydrate_groups(groups)
    |> add_refresh_token()
    |> execute(extract: :hydrated)
  end

  defp to_email(sub) do
    sub
    |> String.replace(~r/\s+/, "-")
    |> String.downcase()
  end

  defp sanitize_email(email) do
    case Console.conf(:org_email_suffix) do
      suffix when is_binary(suffix) and byte_size(suffix) > 0 ->
        String.replace(email, suffix, "")
      _ ->
        email
    end
  end

  def backfill_chats() do
    Repo.all(User)
    |> Enum.map(fn %User{id: id} -> %ChatSequence{user_id: id} end)
    |> Enum.map(&ChatSequence.changeset/1)
    |> Enum.each(&Repo.insert!/1)
  end

  @spec create_refresh_token(User.t) :: refresh_token_resp
  def create_refresh_token(%User{id: user_id}, family_id \\ nil) do
    %RefreshToken{user_id: user_id, family_id: family_id}
    |> RefreshToken.changeset()
    |> Repo.insert()
  end

  defp add_refresh_token(xact) do
    add_operation(xact, :refresh, fn
      %{user: user, token: %RefreshToken{} = prior} -> create_refresh_token(user, RefreshToken.family_id(prior))
      %{user: user} -> create_refresh_token(user)
    end)
    |> add_operation(:hydrated, fn %{refresh: token, user: user} ->
      {:ok, %{user | refresh_token: token}}
    end)
  end

  @doc """
  Determines if a user can refresh their jwt and returns the user back if so.

  The prior refresh token is kept valid for a short grace period so concurrent
  tabs can still refresh if they race with rotation.  If it comes back from another
  address, it was likely stolen.  As we can't know whether the thief or the user was
  first to replace it, their whole session ends and the user has to log in again.
  """
  @spec authorize_refresh(binary) :: user_resp
  def authorize_refresh(token) when is_binary(token) do
    ip = Audits.client_ip()
    case replace_refresh_token(token, ip) do
      {:error, {:reused, %RefreshToken{} = rt}} ->
        Logger.warning("ending a session of user #{rt.user_id}: its refresh token was replaced for #{rt.replaced_ip}, then used from #{ip}")
        with {:ok, _} <- delete_refresh_tokens(rt.user_id, RefreshToken.for_family(rt)),
          do: {:error, "could not fetch refresh token"}
      result -> result
    end
  end
  def authorize_refresh(_), do: {:error, "no refresh token provided"}

  defp replace_refresh_token(token, ip) do
    start_transaction()
    |> add_operation(:lock, fn _ ->
      case get_refresh_token(token) do
        %RefreshToken{user_id: user_id} -> lock_sessions(user_id)
        _ -> {:error, "could not fetch refresh token"}
      end
    end)
    # read again, as it could have been replaced or deleted while waiting for the lock
    |> add_operation(:token, fn _ ->
      with %RefreshToken{user: %User{}} = rt <- Repo.preload(get_refresh_token(token), [:user]),
           {:reused, false} <- {:reused, RefreshToken.reused_elsewhere?(rt, ip) && rt},
           false <- RefreshToken.expired?(rt) do
        {:ok, rt}
      else
        {:reused, rt} -> {:error, {:reused, rt}}
        _ -> {:error, "could not fetch refresh token"}
      end
    end)
    |> add_operation(:user, fn %{token: token} -> {:ok, token.user} end)
    |> add_refresh_token()
    |> add_operation(:retire, fn %{token: token} ->
      token
      |> RefreshToken.retire(ip)
      |> Repo.update()
    end)
    |> execute(extract: :hydrated)
  end

  defp delete_refresh_tokens(user_id, query) do
    start_transaction()
    |> add_operation(:lock, fn _ -> lock_sessions(user_id) end)
    |> add_operation(:delete, fn _ -> {:ok, Repo.delete_all(query)} end)
    |> execute(extract: :delete)
  end

  # Held while replacing or deleting a user's refresh tokens, or a refresh that's underway could add a token to a session
  # that's being ended
  defp lock_sessions(user_id) do
    User.for_ids([user_id])
    |> User.with_lock()
    |> Repo.one()
    |> ok()
  end

  @doc """
  Like `authorize_refresh/1`, but uses a token that was only just created again, and the user then comes back without a
  new one.  Browsers do this on every page load, which shouldn't each create a token.
  """
  @spec renew_session(binary) :: user_resp
  def renew_session(token) when is_binary(token) do
    with %RefreshToken{} = rt <- get_refresh_token(token),
         true <- RefreshToken.fresh?(rt),
         %RefreshToken{user: %User{} = user} <- Repo.preload(rt, [:user]) do
      {:ok, user}
    else
      _ -> authorize_refresh(token)
    end
  end

  def create_service_account(attrs) do
    %User{service_account: true}
    |> User.changeset(attrs)
    |> Repo.insert()
  end

  def update_service_account(attrs, id) do
    get_user!(id)
    |> Repo.preload([:assume_bindings])
    |> User.changeset(attrs)
    |> Repo.update()
  end

  @spec add_github_team_member(binary, binary, binary) :: group_member_resp
  def add_github_team_member(email, org, team) do
    group = "#{org}:#{team}"
    start_transaction()
    |> add_operation(:user, fn _ ->
      case get_user_by_email(email) do
        %User{} = u -> {:ok, u}
        _ -> {:error, "user not found"}
      end
    end)
    |> add_operation(:group, fn _ ->
      case get_group_by_name(group) do
        %Group{} = group -> {:ok, group}
        nil -> {:error, "group #{group} not found"}
      end
    end)
    |> add_operation(:member, fn %{user: u, group: g} ->
      case get_group_member(g.id, u.id) do
        %GroupMember{} = m -> {:ok, m}
        nil -> create_group_member(%{user_id: u.id}, g.id)
      end
    end)
    |> execute(extract: :member)
  end

  @spec create_access_token(map, User.t) :: token_resp
  @doc """
  Creates an access token on behalf of an api caller, refused when static tokens are prohibited, or when unscoped ones are
  and it has no scopes (see the security deployment settings).  Tokens the console mints for itself go through
  `create_access_token/2` directly.
  """
  @spec create_api_access_token(map, User.t) :: token_resp
  def create_api_access_token(args, %User{} = user) do
    with :ok <- not_scoped(user),
         :ok <- not_the_console(user),
         :ok <- static_tokens_allowed(),
         :ok <- unscoped_token_allowed(args),
      do: create_access_token(args, user)
  end

  # a caller authenticated with a scoped token can't mint tokens for itself, or it could trade those scopes for none
  defp not_scoped(%User{scopes: [_ | _]}), do: {:error, "access tokens restricted by scopes can't create access tokens"}
  defp not_scoped(_), do: :ok

  # the console's own user is only ever the console, reaching clusters with jwts it mints for itself (see
  # Console.Guardian.internal_claim/0), never something anyone holds a credential for
  defp not_the_console(%User{email: @console_email}), do: {:error, "access tokens can't be created for the console's own user"}
  defp not_the_console(_), do: :ok

  @doc "Errors when the security deployment settings prohibit api callers from creating static access tokens"
  @spec static_tokens_allowed() :: :ok | error
  def static_tokens_allowed() do
    case Console.Deployments.Settings.fetch() do
      %{security: %{prohibit_static_tokens: true}} -> {:error, "static access tokens are prohibited, use a federated credential instead"}
      _ -> :ok
    end
  end

  @doc "Errors when the token requested has no scopes and the security deployment settings prohibit unscoped tokens"
  @spec unscoped_token_allowed(map) :: :ok | error
  def unscoped_token_allowed(args) do
    case {Enum.filter(args[:scopes] || [], &is_map/1), Console.Deployments.Settings.fetch()} do
      {[_ | _], _} -> :ok
      {_, %{security: %{prohibit_unscoped_tokens: true}}} -> {:error, "access tokens must have scopes, unscoped tokens are prohibited"}
      _ -> :ok
    end
  end

  @doc """
  Deletes every access token of the user the management cluster's controller acts as (console@plural.sh unless it
  impersonates another), the static credential it used before federation.  Admins only.
  """
  @spec remove_root_credentials(User.t) :: {:ok, integer} | error
  def remove_root_credentials(%User{roles: %{admin: true}}) do
    case get_user_by_email(Console.Federation.Mgmt.user_email()) do
      %User{id: id} -> wipe_tokens(AccessToken.for_user(id))
      nil -> {:ok, 0}
    end
  end
  def remove_root_credentials(_), do: {:error, "forbidden"}

  @doc "Deletes every access token in the console.  Admins only."
  @spec wipe_access_tokens(User.t) :: {:ok, integer} | error
  def wipe_access_tokens(%User{roles: %{admin: true}}), do: wipe_tokens(AccessToken)
  def wipe_access_tokens(_), do: {:error, "forbidden"}

  # tokens are cached by hash, so each is evicted as well as deleted, or it would keep working until its entry expired
  defp wipe_tokens(query) do
    {count, stored} = Repo.delete_all(AccessToken.select_token(query))
    Enum.each(stored, &Console.Cache.delete({:access, TokenHash.stored_cache_key(&1)}))
    {:ok, count}
  end

  def create_access_token(args \\ %{}, %User{id: id} = user) do
    %AccessToken{user_id: id}
    |> AccessToken.changeset(args, user)
    |> Repo.insert()
  end

  @doc """
  Creates an access token for a service account, only possible if the acting user can assume the service account
  """
  @spec create_service_account_token(map, boolean, binary, User.t) :: token_resp
  def create_service_account_token(args \\ %{}, refresh \\ false, sa_id, %User{} = user) do
    start_transaction()
    |> add_operation(:sa, fn _ ->
      get_user!(sa_id)
      |> allow(user, :assume)
    end)
    |> add_operation(:wipe, fn %{sa: sa} ->
      case refresh do
        true -> wipe_tokens(AccessToken.for_user(sa.id))
        _ -> {:ok, 0}
      end
    end)
    |> add_operation(:token, fn %{sa: sa} -> create_api_access_token(args, sa) end)
    |> execute(extract: :token)
  end

  @spec delete_access_token(binary, User.t) :: token_resp
  def delete_access_token(token, %User{} = user) when is_binary(token) do
    AccessToken.by_token(token)
    |> Repo.one!()
    |> delete_owned_token(user)
  end

  @spec delete_access_token_by_id(binary, User.t) :: token_resp
  def delete_access_token_by_id(id, user) do
    case Repo.get(AccessToken, id) do
      %AccessToken{} = token -> delete_owned_token(token, user)
      _ -> {:error, "not found"}
    end
  end

  defp delete_owned_token(%AccessToken{user_id: id, token: stored} = token, %User{id: id}) do
    with {:ok, _} = res <- Repo.delete(token) do
      Console.Cache.delete({:access, TokenHash.stored_cache_key(stored)})
      res
    end
  end
  defp delete_owned_token(_, _), do: {:error, "not found"}

  @doc """
  Introspects an access token and returns the token back if it is valid
  """
  @spec introspect_access_token(binary, User.t) :: token_resp
  def introspect_access_token(token, %User{id: id} = user) do
    AccessToken.by_token(token)
    |> AccessToken.unexpired()
    |> Repo.one()
    |> Repo.preload([:user])
    |> case do
      %AccessToken{user: %User{id: ^id}} = token -> {:ok, token}
      %AccessToken{user: %User{service_account: true} = sa} = token ->
        Console.Deployments.Policies.allow(sa, user, :assume)
        |> when_ok(fn _ -> {:ok, token} end)
      _ -> {:error, "cannot introspect this token"}
    end
  end

  defp group_attrs(%{"groups" => [_ | _] = groups}), do: groups
  defp group_attrs(%{"adgroups" => [_ | _] = groups}), do: groups
  defp group_attrs(%{"groups" => group}) when is_binary(group), do: [group]
  defp group_attrs(%{"adgroups" => group}) when is_binary(group), do: [group]
  defp group_attrs(_), do: []

  defp token_attrs(%{"admin" => true} = attrs), do: Map.put(attrs, "roles", %{"admin" => true})
  defp token_attrs(attrs), do: maybe_admin(attrs)

  # the oidc `profile` claim is a profile page url, the avatar is the `picture` claim.
  # some idps (including plural) send the avatar in `profile`, so keep it as a fallback.
  defp clean_profile(%{"picture" => picture} = attrs) when is_binary(picture) and byte_size(picture) > 0,
    do: Map.put(attrs, "profile", picture)
  defp clean_profile(%{"profile" => profile} = attrs) when is_binary(profile),
    do: Map.put(attrs, "profile", profile)
  defp clean_profile(attrs), do: Map.delete(attrs, "profile")

  defp maybe_admin(%{"email" => email} = attrs) do
    Console.conf(:admin_emails)
    |> Enum.member?(email)
    |> case do
      true -> Map.put(attrs, "roles", %{"admin" => true})
      _ -> attrs
    end
  end
  defp maybe_admin(attrs), do: attrs

  @spec create_bootstrap_token(map, User.t) :: bootstrap_token_resp
  def create_bootstrap_token(attrs, %User{id: id} = user) do
    %BootstrapToken{user_id: id}
    |> BootstrapToken.changeset(Map.put_new(attrs, :user_id, id))
    |> allow(user, :write)
    |> when_ok(:insert)
  end

  @spec delete_bootstrap_token(binary, User.t) :: bootstrap_token_resp
  def delete_bootstrap_token(id, %User{} = user) do
    Repo.get(BootstrapToken, id)
    |> allow(user, :write)
    |> when_ok(:delete)
  end

  defp hydrate_groups(transaction, [_ | _] = groups) do
    Enum.map(groups, fn
      group when is_binary(group) -> group
      %{"name" => name} when is_binary(name) -> name
      _ -> nil
    end)
    |> Enum.filter(& &1)
    |> Enum.uniq()
    # temporary credential groups never have members and reserved ones can't be made, an idp naming one mustn't fail the login
    |> Enum.reject(& Group.jit_name?(&1) or Group.reserved_name?(&1))
    |> maybe_whitelist(Console.conf(:groups_whitelist))
    |> Enum.reduce(transaction, fn group, xaction ->
      xaction
      |> add_operation({:group, group}, fn _ ->
        case get_group_by_name(group) do
          %Group{} = group -> {:ok, group}
          nil -> create_group(%{name: group, description: "synced from your OpenId Connect provider by Plural"})
        end
      end)
      |> add_operation({:member, group}, fn %{user: user} = results ->
        group = Map.get(results, {:group, group})
        case get_group_member(group.id, user.id) do
          %GroupMember{} = mem -> {:ok, mem}
          nil -> create_group_member(%{user_id: user.id}, group.id)
        end
      end)
    end)
    |> maybe_remove_members(groups)
  end
  defp hydrate_groups(transaction, _), do: transaction

  defp maybe_whitelist(groups, [_ | _] = whitelist) do
    set = MapSet.new(whitelist)
    Enum.filter(groups, &MapSet.member?(set, &1))
  end
  defp maybe_whitelist(groups, _), do: groups

  defp maybe_remove_members(transaction, [_ | _] = groups) do
    case Console.conf(:oidc_sync) do
      :full ->
        add_operation(transaction, :wipe_groups, fn %{user: user} ->
          GroupMember.for_user(user.id)
          |> GroupMember.without_names(groups)
          |> Repo.delete_all()
          |> ok()
        end)
      _ -> transaction
    end
  end
  defp maybe_remove_members(transaction, _), do: transaction

  @spec create_role(map) :: role_resp
  def create_role(attrs) do
    with :ok <- no_jit_bindings(attrs) do
      %Role{}
      |> Role.changeset(attrs)
      |> Repo.insert()
    end
  end

  @spec update_role(map, binary) :: role_resp
  def update_role(attrs, id) do
    with :ok <- no_jit_bindings(attrs) do
      get_role!(id)
      |> Repo.preload([:role_bindings])
      |> Role.changeset(attrs)
      |> Repo.update()
    end
  end

  # a jit group bound to a role would let any approver mint that role temporarily, the db refuses it too
  defp no_jit_bindings(%{role_bindings: [_ | _] = bindings}) do
    ids = Enum.map(bindings, & &1[:group_id]) |> Enum.filter(& &1)
    case Group.jit_in(ids) |> Repo.exists?() do
      false -> :ok
      true -> {:error, "temporary credential groups cannot be bound to roles"}
    end
  end
  defp no_jit_bindings(_), do: :ok

  @spec delete_role(binary) :: role_resp
  def delete_role(id) do
    get_role!(id)
    |> Repo.delete()
  end

  def upsert_group(name) do
    case get_group_by_name(name) do
      %Group{} = group -> {:ok, group}
      nil -> create_group(%{name: name, description: "set up for you by Plural"})
    end
  end

  @doc """
  The `plrl:jit:*` group of a temporary credential, only ever made through `Console.Deployments.TemporaryCredentials`.
  It's never a normal group: it has no members, and can't be created, renamed or deleted like one.
  """
  @spec upsert_jit_group(binary) :: group_resp
  def upsert_jit_group(name) do
    case {Group.jit_name?(name), get_group_by_name(name)} do
      {false, _} -> {:error, "#{name} isn't a temporary credential group"}
      {_, %Group{} = group} -> {:ok, group}
      {_, nil} -> do_create_group(%{name: name, description: "a temporary credential's group, managed by Plural"})
    end
  end

  @spec create_group(map, list(binary) | nil) :: group_resp
  def create_group(attrs, user_ids \\ nil) do
    case jit_attrs?(attrs) do
      true -> {:error, "#{Group.jit_prefix()}* groups are made by temporary credentials, not by hand"}
      false -> do_create_group(attrs, user_ids)
    end
  end

  defp do_create_group(attrs, user_ids \\ nil) do
    start_transaction()
    |> add_operation(:group, fn _ ->
      %Group{}
      |> Group.changeset(attrs)
      |> Repo.insert()
    end)
    |> add_operation(:members, fn
      %{group: %Group{id: id, global: true}} ->
        Repo.all(User)
        |> Enum.map(&timestamped(%{user_id: &1.id, group_id: id}))
        |> then(&Repo.insert_all(GroupMember, &1))
        |> ok()
      %{group: %Group{}} -> {:ok, []}
    end)
    |> add_user_ids_to_new_group(user_ids)
    |> execute(extract: :group)
  end

  @spec delete_group(binary) :: group_resp
  def delete_group(group_id) do
    get_group!(group_id)
    |> not_jit()
    |> when_ok(&Repo.delete/1)
  end

  @spec update_group(map, binary) :: group_resp
  def update_group(attrs, group_id) do
    start_transaction()
    |> add_operation(:group, fn _ ->
      with {:ok, group} <- not_jit(get_group!(group_id)),
           false <- jit_attrs?(attrs) do
        group
        |> Group.changeset(attrs)
        |> Repo.update()
      else
        true -> {:error, "a group can't be renamed to a temporary credential group"}
        err -> err
      end
    end)
    |> add_operation(:members, fn
      %{group: %Group{id: id, global: true, global_changed: true}} ->
        User.not_in_group(id)
        |> Repo.all()
        |> Enum.map(&timestamped(%{user_id: &1.id, group_id: id}))
        |> then(&Repo.insert_all(GroupMember, &1))
        |> ok()
      _ -> {:ok, []}
    end)
    |> execute(extract: :group)
  end

  defp not_jit(%Group{jit: true}), do: {:error, "temporary credential groups are managed by their credential and can't be edited"}
  defp not_jit(%Group{} = group), do: {:ok, group}

  defp jit_attrs?(%{name: name}) when is_binary(name), do: Group.jit_name?(name)
  defp jit_attrs?(_), do: false

  @spec create_group_member(map, binary) :: group_member_resp
  def create_group_member(%{user_id: user_id} = attrs, group_id) do
    case get_group!(group_id) do
      %Group{jit: true} -> {:error, "temporary credential groups cannot have members"}
      _ -> do_create_group_member(attrs, user_id, group_id)
    end
  end

  defp do_create_group_member(attrs, user_id, group_id) do
    case get_group_member(group_id, user_id) do
      nil -> %GroupMember{group_id: group_id, user_id: user_id}
      %GroupMember{} = gm -> gm
    end
    |> GroupMember.changeset(attrs)
    |> Repo.insert_or_update()
  end

  @spec delete_group_member(binary, binary) :: group_member_resp
  def delete_group_member(group_id, user_id) do
    get_group_member!(group_id, user_id)
    |> Repo.delete()
  end

  defp add_user_ids_to_new_group(transaction, [_ | _] = user_ids) do
    Enum.reduce(user_ids, transaction, fn user_id, xaction ->
      add_operation(xaction, {:member, user_id}, fn
        %{group: %Group{global: true}} -> {:ok, :skipped}
        %{group: %Group{id: group_id}} ->
          get_user!(user_id)
          %GroupMember{}
          |> GroupMember.changeset(%{user_id: user_id, group_id: group_id})
          |> Repo.insert()
      end)
    end)
  end
  defp add_user_ids_to_new_group(transaction, _), do: transaction

  @spec create_user(map, binary | Invite.t) :: user_resp
  def create_user(attrs, %Invite{email: email}) do
    with :ok <- password_login_allowed(),
      do: Map.take(attrs, @signup_attrs) |> Map.put(:email, email) |> create_user()
  end
  def create_user(attrs, invite_id) when is_binary(invite_id),
    do: create_user(attrs, get_invite!(invite_id))

  @spec create_persona(map) :: persona_resp
  def create_persona(attrs) do
    %Persona{}
    |> Persona.changeset(attrs)
    |> Repo.insert()
  end

  @spec update_persona(map, binary) :: persona_resp
  def update_persona(attrs, id) do
    Repo.get(Persona, id)
    |> Repo.preload([:bindings])
    |> Persona.changeset(attrs)
    |> Repo.update()
  end

  @spec delete_persona(binary) :: persona_resp
  def delete_persona(id) do
    Repo.get(Persona, id)
    |> Repo.delete()
  end

  @spec disable_user(binary, boolean, User.t) :: user_resp
  def disable_user(user_id, disable, %User{}) do
    get_user!(user_id)
    |> User.changeset(%{deleted_at: (if disable, do: Timex.now(), else: nil)})
    |> Repo.update()
  end

  @spec login_user(binary, binary) :: user_resp
  def login_user(email, password) do
    with :ok <- password_login_allowed() do
      do_login_user(email, password)
    end
  end

  defp password_login_allowed() do
    case Console.conf(:plural_login) || Console.conf(:oidc_login) do
      true -> {:error, "password login is disabled when plural or oidc login is enabled"}
      _ -> :ok
    end
  end

  defp do_login_user(email, password) do
    start_transaction()
    |> add_operation(:user, fn _ ->
      get_user_by_email!(email)
      |> validate_password(password)
    end)
    |> add_refresh_token()
    |> execute(extract: :hydrated)
  end

  @doc """
  Marks a list of user ids as having been digested
  """
  @spec digested([binary]) :: {integer, any}
  def digested(user_ids) do
    User.for_ids(user_ids)
    |> Repo.update_all(set: [last_digest_at: Timex.now()])
  end

  @doc """
  Wipes all active refresh tokens for the given user
  """
  @spec logout_user(User.t) :: user_resp
  def logout_user(%User{} = user) do
    with {:ok, _} <- delete_refresh_tokens(user.id, RefreshToken.for_user(user.id)),
      do: {:ok, user}
  end

  @doc """
  Determines if a service account can be assumed by the acting user
  """
  @spec impersonate_service_account(User.t | binary, User.t) :: user_resp
  def impersonate_service_account(%User{} = sa, %User{} = user),
    do: Console.Deployments.Policies.allow(sa, user, :assume)
  def impersonate_service_account(email, %User{} = user) when is_binary(email) do
    get_user_by_email!(email)
    |> impersonate_service_account(user)
  end

  @spec mark_read(User.t, :read | :build) :: user_resp
  def mark_read(%User{} = user, type \\ :read) do
    key = read_timestamp(type)
    Ecto.Changeset.change(user, %{key => Timex.now()})
    |> Repo.update()
  end

  defp read_timestamp(:build), do: :build_timestamp
  defp read_timestamp(_), do: :read_timestamp

  # the console's own user never signs in, whatever password it was ever given
  defp validate_password(%User{email: @console_email}, _), do: {:error, :invalid_password}
  defp validate_password(%User{deleted_at: nil} = user, pwd) do
    case Argon2.verify_pass(pwd, user.password_hash) do
      true -> {:ok, user}
      _ -> {:error, :invalid_password}
    end
  end
  defp validate_password(_, _), do: {:error, :disabled_user}

  defp notify({:ok, %User{} = user}, :create),
    do: handle_notify(PubSub.UserCreated, user)
  defp notify(error, _), do: error
end
