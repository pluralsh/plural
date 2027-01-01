defmodule Console.GraphQl.Resolvers.User do
  use Console.GraphQl.Resolvers.Base, model: Console.Schema.User
  alias Console.Schema.{
    Group,
    GroupMember,
    Role,
    RoleBinding,
    Notification,
    AccessToken,
    AccessTokenAudit,
    PolicyBinding,
    Persona,
    RefreshToken
  }
  alias Console.Services.{Users, OAuth}
  require Logger

  def query(Group, _), do: Group
  def query(Role, _), do: Role
  def query(RoleBinding, _), do: RoleBinding
  def query(PolicyBinding, _), do: PolicyBinding
  def query(Persona, _), do: Persona
  def query(_, _), do: User

  def get_user(%{email: email}, _), do: {:ok, Users.get_user_by_email!(email)}

  def get_group(%{name: name}, _), do: {:ok, Users.get_group_by_name!(name)}

  def get_persona(%{id: id}, _), do: {:ok, Users.get_persona(id)}

  def login_link(%{key: k}, _) do
    Console.conf(:login_link)
    |> Map.new()
    |> case do
      %{key: ^k, email: email} when is_binary(email) ->
        with %User{} = user <- Users.get_user_by_email(email),
             # browsers only keep the jwt in memory, so without one a reload would end the session
             {:ok, token} <- Users.create_refresh_token(user) do
          with_jwt({:ok, %{user | refresh_token: token}})
        else
          _ -> {:error, "unauthorized"}
        end
      _ -> {:error, "unauthorized"}
    end
  end

  def list_service_accounts(args, _) do
    User.service_account()
    |> User.ordered()
    |> maybe_search(User, args)
    |> paginate(args)
  end

  def list_users(args, _) do
    User.ordered()
    |> maybe_search(User, args)
    |> paginate(args)
  end

  def list_groups(args, _) do
    Group.ordered()
    |> maybe_search(Group, args)
    |> paginate(args)
  end

  def list_roles(args, _) do
    Role.ordered()
    |> maybe_search(Role, args)
    |> paginate(args)
  end

  def list_notifications(args, %{context: %{current_user: user}}) do
    Notification.ordered()
    |> filter_unread(args, user)
    |> paginate(args)
  end

  def list_tokens(args, %{context: %{current_user: user}}) do
    AccessToken.for_user(user.id)
    |> AccessToken.ordered()
    |> paginate(args)
  end

  def list_token_audits(args, %{source: %{id: id}}) do
    AccessTokenAudit.for_token(id)
    |> AccessTokenAudit.ordered()
    |> paginate(args)
  end

  def list_personas(user, _, _) do
    Persona.for_user(user)
    |> Console.Repo.all()
    |> ok()
  end

  def list_personas(args, _) do
    Persona.ordered()
    |> paginate(args)
  end

  def list_refresh_tokens(args, %{context: %{current_user: user}}) do
    RefreshToken.for_user(user.id)
    |> paginate(args)
  end

  @doc "Tokens are hashed at rest, so the real value is only available on the struct that just minted it"
  def reveal_token(token, _, _), do: {:ok, Console.Schema.TokenHash.reveal(token)}

  def logout(_, %{context: %{current_user: user}}), do: Users.logout_user(user)

  # a blank token means the one in the session's cookie, only there for clients that opted into it
  def refresh(%{token: ""}, %{context: %{refresh_cookie: %{token: token}}}) when is_binary(token) and token != "" do
    Users.renew_session(token)
    |> with_jwt()
  end
  def refresh(%{token: token}, _) do
    Users.authorize_refresh(token)
    |> with_jwt()
  end

  defp filter_unread(query, %{all: true}, _), do: query
  defp filter_unread(query, _, user), do: Notification.unread(query, user)

  def login_info(args, _) do
    case Console.conf(:plural_login) do
      true -> {:ok, %{
        oidc_uri: OAuth.redirect_uri(args[:redirect]),
        external: Console.conf(:oidc_login),
        oidc_name: Console.conf(:oidc_name)
      }}
      false -> {:ok, %{oidc_uri: nil}}
    end
  end

  def sudo_login_info(args, %{context: %{current_user: user}}) do
    with {:ok, uri} <- Console.Sudo.login_url(user, args[:redirect]),
      do: {:ok, %{oidc_uri: uri, external: Console.conf(:oidc_login), oidc_name: Console.conf(:oidc_name)}}
  end

  def sudo_callback(args, %{context: %{current_user: user}}),
    do: Console.Sudo.callback(user, args)

  def oauth_callback(args, _) do
    with {:ok, claims} <- OAuth.retrieve_claims(args) do
      Map.new(claims, fn
        {k, :null} -> {k, nil}
        {k, v} -> {k, v}
      end)
      |> Users.bootstrap_user()
      |> with_jwt()
    else
      error ->
        Logger.info("Failed to negotiate oauth callback: #{inspect(error)}")
        {:error, :invalid_code}
    end
  end

  defp maybe_search(query, mod, %{q: search}) when is_binary(search), do: mod.search(query, search)
  defp maybe_search(query, _, _), do: query

  def list_group_members(%{group_id: group_id} = args, _) do
    GroupMember.for_group(group_id)
    |> paginate(args)
  end

  def read_notifications(_, %{context: %{current_user: user}}),
    do: Users.mark_read(user)

  def mark_read(args, %{context: %{current_user: user}}),
    do: Users.mark_read(user, Map.get(args, :type, :notification))

  def resolve_role(%{id: role_id}, _), do: {:ok, Users.get_role!(role_id)}

  def resolve_invite(%{id: secure_id}, _),
    do: {:ok, Users.get_invite(secure_id)}

  def resolve_token(%{id: id}, %{context: %{current_user: %{id: user_id}}}) when is_binary(id) do
    case Console.Repo.get!(AccessToken, id) do
      %AccessToken{user_id: ^user_id} = token -> {:ok, token}
      _ -> {:error, "forbidden"}
    end
  end
  def resolve_token(%{token: token}, %{context: %{current_user: user}}) when is_binary(token),
    do: Users.introspect_access_token(token, user)
  def resolve_token(_, _), do: {:error, "must provide either an id or a token"}

  def signin_user(%{email: email, password: password}, _) do
    Users.login_user(email, password)
    |> with_jwt()
  end

  def signup_user(%{invite_id: invite_id, attributes: attrs}, _) do
    Users.create_user(attrs, invite_id)
    |> with_jwt()
  end


  def update_user(%{id: id, attributes: attrs}, %{context: %{current_user: user}})
    when is_binary(id), do: Users.update_user(attrs, id, user)
  def update_user(%{attributes: attrs}, %{context: %{current_user: user}}),
    do: Users.update_user(attrs, user)

  def create_user(%{attributes: attrs}, _),
    do: Users.create_user(attrs)

  def upsert_user(%{attributes: attrs}, %{context: %{current_user: user}}),
    do: Users.upsert_user(attrs, user)

  def delete_user(%{id: id}, %{context: %{current_user: user}}),
    do: Users.delete_user(id, user)

  def create_invite(%{attributes: attrs}, _),
    do: Users.create_invite(attrs)

  def create_group(%{attributes: attrs} = args, _),
    do: Users.create_group(attrs, args[:user_ids])

  def delete_group(%{group_id: group_id}, _),
    do: Users.delete_group(group_id)

  def update_group(%{attributes: attrs, group_id: group_id}, _),
    do: Users.update_group(attrs, group_id)

  def create_group_member(%{group_id: group_id, user_id: user_id}, _),
    do: Users.create_group_member(%{user_id: user_id}, group_id)

  def delete_group_member(%{group_id: group_id, user_id: user_id}, _),
    do: Users.delete_group_member(group_id, user_id)

  def impersonate(%{email: email}, %{context: %{current_user: user}}) do
    Users.impersonate_service_account(email, user)
    |> with_jwt()
  end

  def create_role(%{attributes: attrs}, _) do
    with_permissions(attrs)
    |> Users.create_role()
  end

  def update_role(%{attributes: attrs, id: id}, _) do
    with_permissions(attrs)
    |> Users.update_role(id)
  end

  def delete_role(%{id: id}, _), do: Users.delete_role(id)

  def create_service_account(%{attributes: attrs}, _), do: Users.create_service_account(attrs)

  def update_service_account(%{attributes: attrs, id: id}, _), do: Users.update_service_account(attrs, id)

  # through the policy layer like `serviceAccountAccessToken`, so a scoped caller's token must reach this service account
  def create_access_token(%{id: id} = args, %{context: %{current_user: user}}) do
    case Users.get_user!(id) do
      %User{service_account: true} -> Users.create_service_account_token(Map.take(args, [:scopes, :expiry]), false, id, user)
      _ -> {:error, "forbidden"}
    end
  end

  def create_access_token(args, %{context: %{current_user: user}}),
    do: Users.create_api_access_token(args, user)

  def remove_root_credentials(_, %{context: %{current_user: user}}) do
    with {:ok, count} <- Users.remove_root_credentials(user),
      do: {:ok, %{deleted: count}}
  end

  def wipe_access_tokens(_, %{context: %{current_user: user}}) do
    with {:ok, count} <- Users.wipe_access_tokens(user),
      do: {:ok, %{deleted: count}}
  end

  def create_service_account_token(%{id: id} = args, %{context: %{current_user: user}}),
    do: Users.create_service_account_token(args[:attributes] || %{}, args[:refresh], id, user)

  def delete_access_token(%{token: token}, %{context: %{current_user: user}}) when is_binary(token),
    do: Users.delete_access_token(token, user)

  def delete_access_token(%{id: id}, %{context: %{current_user: user}}) when is_binary(id),
    do: Users.delete_access_token_by_id(id, user)

  def create_bootstrap_token(%{attributes: attrs}, %{context: %{current_user: user}}),
    do: Users.create_bootstrap_token(attrs, user)

  def delete_bootstrap_token(%{id: id}, %{context: %{current_user: user}}),
    do: Users.delete_bootstrap_token(id, user)

  def create_persona(%{attributes: attrs}, _),
    do: Users.create_persona(attrs)

  def update_persona(%{id: id, attributes: attrs}, _),
    do: Users.update_persona(attrs, id)

  def delete_persona(%{id: id}, _),
    do: Users.delete_persona(id)

  defp with_permissions(%{permissions: perms} = attrs) when is_list(perms) do
    perm_set = MapSet.new(perms)
    permissions = Role.permissions() |> Enum.map(& {&1, MapSet.member?(perm_set, &1)}) |> Enum.into(%{})
    Map.put(attrs, :permissions, permissions)
  end
  defp with_permissions(attrs), do: attrs

  @colors ~w(#6b5b95 #d64161 #ff7b25 #103A50 #CDCCC2 #FDC401 #8E5B3C #020001 #2F415B)

  def background_color(%{id: id}) do
    stripped = String.replace(id, "-", "")
    {integral, _} = Integer.parse(stripped, 16)
    {:ok, Enum.at(@colors, rem(integral, length(@colors)))}
  end

  # scripts in the page can get at it, so it's kept short.  The frontend renews it 5 minutes early, which
  # `RefreshToken.fresh?/1` has to stay under
  @session_ttl {15, :minutes}

  # the jwt of an interactive login, the only one a console elevation reaches, see `Console.Guardian.session_claims/0`
  defp with_jwt({:ok, user}) do
    with {:ok, token, _} <- Console.Guardian.encode_and_sign(user, Console.Guardian.session_claims(), ttl: @session_ttl),
        do: {:ok, %{user | jwt: token}}
  end
  defp with_jwt(error), do: error
end
