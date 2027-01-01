defmodule Console.GraphQl.Users do
  use Console.GraphQl.Schema.Base
  alias Console.GraphQl.Resolvers.{User, Deployments}
  alias Console.Middleware.{AllowJwt, Deprecated, RateLimit, RefreshCookie, Sandboxed}
  alias Console.Schema.Notification.{Severity, Status}

  # existing ones still apply and can be deleted
  @roles_deprecated "roles are no longer supported, give users and groups access with policy bindings"

  enum_from_list :permission, Console.Schema.Role, :permissions, []
  ecto_enum :severity, Severity
  ecto_enum :notification_status, Status
  ecto_enum :persona_role, Console.Schema.Persona.Role
  ecto_enum :homepage, Console.Schema.User.Homepage

  enum :read_type do
    value :notification
    value :build
  end

  input_object :user_attributes do
    field :name,                :string
    field :email,               :string
    field :password,            :string
    field :homepage,            :homepage
    field :roles,               :user_role_attributes
    field :email_settings,      :email_settings_attributes
    field :signing_private_key, :string
  end

  input_object :service_account_attributes do
    field :name,             :string
    field :email,            :string
    field :roles,            :user_role_attributes
    field :allowed_scopes,   list_of(non_null(:string))
    field :assume_bindings,  list_of(:policy_binding_attributes)
  end

  input_object :user_role_attributes do
    field :admin, :boolean
  end

  input_object :email_settings_attributes do
    field :digest, :boolean, description: "whether you want to receive digest emails"
  end

  input_object :invite_attributes do
    field :email, :string
  end

  input_object :scope_attributes do
    field :api,        :string
    field :apis,       list_of(non_null(:string))
    field :identifier, :string
    field :ids,        list_of(non_null(:string))
  end

  input_object :group_attributes do
    field :name,        non_null(:string)
    field :description, :string
    field :global,      :boolean
  end

  input_object :role_attributes do
    field :name,          :string
    field :description,   :string
    field :repositories,  list_of(:string)
    field :role_bindings, list_of(:binding_attributes)
    field :permissions,   list_of(:permission)
  end

  input_object :binding_attributes do
    field :id,       :id
    field :user_id,  :id
    field :group_id, :id
  end

  input_object :persona_attributes do
    field :name,          :string
    field :description,   :string, description: "longform description of this persona"
    field :configuration, :persona_configuration_attributes
    field :role,          :persona_role, description: "the role of this persona, controls the behavior of the homepage"
    field :bindings,      list_of(:binding_attributes)
  end

  input_object :persona_configuration_attributes do
    field :all,         :boolean, description: "enable full ui for this persona"
    field :home,        :persona_home_attributes, description: "configuration for the homepage for the given persona"
    field :deployments, :persona_deployment_attributes, description: "enable individual parts of the deployments views"
    field :flows,       :persona_flows_attributes, description: "enable individual parts of the flows views"
    field :sidebar,     :persona_sidebar_attributes, description: "enable individual aspects of the sidebar"
    field :services,    :persona_services_attributes, description: "enable individual parts of the services views"
    field :settings,    :persona_settings_attributes, description: "enable individual settings tabs"
    field :ai,          :persona_ai_attributes, description: "enable individual parts of the ai views"
  end

  input_object :persona_deployment_attributes do
    field :clusters,     :boolean
    field :deployments,  :boolean
    field :repositories, :boolean
    field :services,     :boolean
    field :pipelines,    :boolean
    field :providers,    :boolean
    field :add_ons,      :boolean
  end

  input_object :persona_flows_attributes do
    field :permissions, :boolean
    field :start_workbench_job, :boolean
    field :workbenches, :boolean
    field :pipelines,   :boolean
    field :previews,    :boolean
  end

  input_object :persona_sidebar_attributes do
    field :cd,            :boolean
    field :audits,        :boolean
    field :kubernetes,    :boolean
    field :pull_requests, :boolean
    field :flows,         :boolean
    field :workbenches,   :boolean
    field :settings,      :boolean
    field :backups,       :boolean
    field :stacks,        :boolean
    field :security,      :boolean
    field :cost,          :boolean
    field :ai,            :boolean
  end

  input_object :persona_home_attributes do
    field :manager,  :boolean
    field :security, :boolean
  end

  input_object :persona_services_attributes do
    field :secrets, :boolean
    field :configuration, :boolean
  end

  input_object :persona_settings_attributes do
    field :user_management,   :boolean
    field :global,            :boolean
    field :ai,                :boolean
    field :webhooks,          :boolean
    field :chatbots,          :boolean
    field :cloud_connections, :boolean
    field :projects,          :boolean
    field :notifications,     :boolean
    field :audits,            :boolean
    field :access_tokens,     :boolean
  end

  input_object :persona_ai_attributes do
    field :pr,  :boolean
  end

  input_object :bootstrap_token_attributes do
    field :user_id,    :id, description: "An optional external user id to be the user identity for this bootstrap token in audit logs"
    field :project_id, non_null(:id), description: "the project all clusters spawned by this bootstrap token are put into"
  end

  @desc "The attributes of an access token"
  input_object :access_token_attributes do
    field :scopes, list_of(:scope_attributes)
    field :expiry, :string, description: "the ttl of the access token, e.g. 1h, 1d, 1w"
  end

  object :user do
    field :id,              non_null(:id)
    field :name,            non_null(:string)
    field :email,           non_null(:string)
    field :homepage,        :homepage
    field :deleted_at,      :datetime
    field :profile,         :string
    field :plural_id,       :string
    field :roles,           :user_roles
    field :email_settings,  :email_settings
    field :read_timestamp,  :datetime
    field :build_timestamp, :datetime
    field :refresh_token,   :refresh_token
    field :allowed_scopes,  list_of(non_null(:string))

    field :assume_bindings, list_of(:policy_binding), resolve: dataloader(User)
    field :groups, list_of(:group), resolve: dataloader(User)

    field :personas, list_of(:persona), resolve: &User.list_personas/3

    field :bound_roles,     list_of(:role), resolve: fn user, _, _ ->
      {:ok, Console.Schema.User.roles(user)}
    end

    field :jwt, :string, resolve: fn
      %{jwt: jwt}, _, %{context: %{allow_jwt: true}} -> {:ok, jwt}
      _, _, _ -> {:error, "forbidden"}
    end

    field :unread_notifications, :integer, resolve: fn
      %{id: uid} = user, _, %{context: %{current_user: %{id: uid}}} ->
        {:ok, Console.Services.Users.unread_notifications(user)}
      _, _, _ -> {:error, "you can only query unread notifications for yourself"}
    end

    field :background_color, :string, resolve: fn
      user, _, _ -> User.background_color(user)
    end

    timestamps()
  end

  object :refresh_token do
    field :id,    non_null(:id)
    # tokens are hashed at rest, so the usable token is only available on the response that minted it
    field :token, non_null(:string), description: "the token to use to request a refresh", resolve: &User.reveal_token/3

    timestamps()
  end

  object :user_roles do
    field :admin, :boolean
  end

  object :email_settings do
    field :digest, :boolean, description: "whether you want to receive digest emails"
  end

  object :invite do
    field :secure_id, non_null(:string)
    field :email, :string
  end

  object :group do
    field :id,          non_null(:id)
    field :name,        non_null(:string)
    field :description, :string
    field :global,      :boolean, description: "automatically adds all users in the system to this group"
    field :jit,         :boolean, description: "a temporary credential's group (named plrl:jit:*), which never has members and is only carried by that credential's jwt"
    field :member_count, :integer, description: "number of users in this group", resolve: fn
      %{id: id}, _, %{context: %{loader: loader}} ->
        manual_dataloader(loader, Console.GraphQl.Resolvers.GroupMemberCountLoader, :group, id)
    end

    timestamps()
  end

  object :group_member do
    field :id, non_null(:id)
    field :user, :user, resolve: dataloader(User)
    field :group, :group, resolve: dataloader(User)

    timestamps()
  end

  object :role do
    field :id,           non_null(:id)
    field :name,         non_null(:string)
    field :description,  :string
    field :repositories, list_of(:string)
    field :permissions,  list_of(:permission), resolve: fn role, _, _ -> {:ok, Console.Schema.Role.permissions(role)} end
    field :role_bindings, list_of(:role_binding), resolve: dataloader(User)

    timestamps()
  end

  object :role_binding do
    field :id,    non_null(:id)
    field :user,  :user, resolve: dataloader(User)
    field :group, :group, resolve: dataloader(User)

    timestamps()
  end

  @desc "proof of a recent re-login, sent in the x-plural-sudo header to perform sensitive actions"
  object :sudo_token do
    field :token,      non_null(:string)
    field :expires_at, non_null(:datetime)
  end

  object :login_info do
    field :oidc_uri,  :string
    field :external,  :boolean
    field :oidc_name, :string
  end

  object :notification do
    field :id,          non_null(:id)
    field :title,       non_null(:string)
    field :description, :string
    field :fingerprint, non_null(:string)
    field :status,      :notification_status
    field :labels,      :map
    field :annotations, :map
    field :repository,  non_null(:string)
    field :seen_at,     :datetime
    field :severity,    :severity

    timestamps()
  end

  object :token_wipe do
    field :deleted, non_null(:integer), description: "how many access tokens were deleted"
  end

  object :access_token do
    field :id,    :id
    # tokens are hashed at rest, so the usable token is only available on the response that minted it
    field :token, :string, resolve: &User.reveal_token/3

    field :scopes, list_of(:access_token_scope)

    connection field :audits, node_type: :access_token_audit do
      middleware Feature, :audit
      resolve &User.list_token_audits/2
    end

    timestamps()
  end

  object :access_token_scope do
    field :api,        :string
    field :apis,       list_of(non_null(:string))
    field :identifier, :string
    field :ids,        list_of(non_null(:string))
  end

  object :access_token_audit do
    field :id,        :id
    field :ip,        :string
    field :timestamp, :datetime
    field :count,     :integer
    field :city,      :string
    field :country,   :string
    field :latitude,  :string
    field :longitude, :string

    timestamps()
  end

  object :persona do
    field :id,            non_null(:id)
    field :name,          non_null(:string), description: "the name for this persona"
    field :description,   :string, description: "longform description of this persona"
    field :role,          :persona_role, description: "the role of this persona"
    field :configuration, :persona_configuration, description: "the ui configuration for this persona (additive across personas)"
    field :bindings,      list_of(:policy_binding),
      resolve: dataloader(Deployments), description: "the group bindings for this persona"

    timestamps()
  end

  object :persona_configuration do
    field :all,         :boolean, description: "enable full ui for this persona"
    field :home,        :persona_home, description: "settings for the home page for this persona"
    field :deployments, :persona_deployment, description: "enable individual parts of the deployments views"
    field :flows,       :persona_flows, description: "enable individual parts of the flows views"
    field :sidebar,     :persona_sidebar, description: "enable individual aspects of the sidebar"
    field :services,    :persona_services, description: "enable individual parts of the services views"
    field :settings,    :persona_settings, description: "enable individual settings tabs"
    field :ai,          :persona_ai, description: "enable individual parts of the ai views"
  end

  object :persona_deployment do
    field :clusters,     :boolean
    field :deployments,  :boolean
    field :repositories, :boolean
    field :services,     :boolean
    field :pipelines,    :boolean
    field :providers,    :boolean
    field :add_ons,      :boolean
  end

  object :persona_flows do
    field :permissions, :boolean
    field :start_workbench_job, :boolean
    field :workbenches, :boolean
    field :pipelines,   :boolean
    field :previews,    :boolean
  end

  object :persona_sidebar do
    field :cd,            :boolean
    field :audits,        :boolean
    field :kubernetes,    :boolean
    field :pull_requests, :boolean
    field :flows,         :boolean
    field :workbenches,   :boolean
    field :settings,      :boolean
    field :backups,       :boolean
    field :stacks,        :boolean
    field :security,      :boolean
    field :cost,          :boolean
    field :ai,            :boolean
  end

  object :persona_home do
    field :manager,  :boolean
    field :security, :boolean
  end

  object :persona_services do
    field :secrets,       :boolean
    field :configuration, :boolean
  end

  object :persona_settings do
    field :user_management,   :boolean
    field :global,            :boolean
    field :ai,                :boolean
    field :webhooks,          :boolean
    field :chatbots,          :boolean
    field :cloud_connections, :boolean
    field :projects,          :boolean
    field :notifications,     :boolean
    field :audits,            :boolean
    field :access_tokens,     :boolean
  end

  object :persona_ai do
    field :pr,  :boolean
  end

  @desc "A restricted token meant only for use in registering clusters, esp for edge devices"
  object :bootstrap_token do
    field :id,       non_null(:id)
    # tokens are hashed at rest, so the usable token is only available on the response that minted it
    field :token,    non_null(:string), description: "the token to use when bootstrapping clusters", resolve: &User.reveal_token/3

    field :user,    :user,    resolve: dataloader(User)
    field :project, :project, resolve: dataloader(Deployments), description: "the project for all clusters to live within"

    timestamps()
  end

  connection node_type: :user
  connection node_type: :group
  connection node_type: :group_member
  connection node_type: :role
  connection node_type: :notification
  connection node_type: :access_token
  connection node_type: :access_token_audit
  connection node_type: :persona
  connection node_type: :refresh_token

  delta :notification

  object :public_user_queries do
    field :me, :user do
      middleware Authenticated

      resolve fn _, %{context: %{current_user: user}} -> {:ok, user} end
    end
  end

  object :user_queries do
    field :user, :user do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :read
      arg :email, non_null(:string)

      resolve &User.get_user/2
    end

    field :group, :group do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :read
      arg :name, non_null(:string)

      resolve &User.get_group/2
    end

    connection field :users, node_type: :user do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :read
      arg :q, :string

      resolve &User.list_users/2
    end

    connection field :service_accounts, node_type: :user do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :read
      arg :q, :string

      resolve &User.list_service_accounts/2
    end

    field :login_info, :login_info do
      arg :redirect, :string

      resolve &User.login_info/2
    end

    @desc "the url of your identity provider forcing you to log in again, to enter sudo mode"
    field :sudo_login_info, :login_info do
      middleware Authenticated
      arg :redirect, :string

      safe_resolve &User.sudo_login_info/2
    end

    field :invite, :invite do
      arg :id, non_null(:string)

      resolve &User.resolve_invite/2
    end

    connection field :groups, node_type: :group  do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :read
      arg :q, :string

      resolve &User.list_groups/2
    end

    connection field :group_members, node_type: :group_member  do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :read
      arg :group_id, non_null(:id)

      resolve &User.list_group_members/2
    end

    field :role, :role do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :read

      safe_resolve &User.resolve_role/2
    end

    connection field :roles, node_type: :role do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :read
      arg :q, :string

      resolve &User.list_roles/2
    end

    connection field :notifications, node_type: :notification do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :read
      arg :all, :boolean

      resolve &User.list_notifications/2
    end

    connection field :access_tokens, node_type: :access_token do
      middleware Authenticated
      resolve &User.list_tokens/2
    end

    field :access_token, :access_token do
      middleware Authenticated
      arg :id,    :id
      arg :token, :string

      resolve &User.resolve_token/2
    end

    field :persona, :persona do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :read
      arg :id, non_null(:id)

      resolve &User.get_persona/2
    end

    connection field :personas, node_type: :persona do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :read

      resolve &User.list_personas/2
    end

    connection field :refresh_tokens, node_type: :refresh_token do
      middleware Authenticated

      resolve &User.list_refresh_tokens/2
    end

    field :refresh, :user do
      middleware AllowJwt
      arg :token, non_null(:string), description: "the refresh token, blank to use the one in the refresh cookie (needs the x-plural-refresh-cookie header)"

      resolve &User.refresh/2
      middleware RefreshCookie, :refresh
    end
  end

  object :user_mutations do
    field :sign_in, :user do
      middleware AllowJwt
      arg :email,    non_null(:string)
      arg :password, non_null(:string)
      middleware RateLimit, by: :email

      safe_resolve &User.signin_user/2
      middleware RefreshCookie
    end

    field :logout, :user do
      middleware Authenticated

      safe_resolve &User.logout/2
      middleware RefreshCookie, :logout
    end

    field :login_link, :user do
      middleware AllowJwt
      arg :key, non_null(:string)
      middleware RateLimit

      safe_resolve &User.login_link/2
      middleware RefreshCookie
    end

    field :read_notifications, :user do
      middleware Authenticated

      safe_resolve &User.read_notifications/2
    end

    field :signup, :user do
      middleware AllowJwt
      middleware Sandboxed
      arg :invite_id, non_null(:string)
      arg :attributes, non_null(:user_attributes)
      middleware RateLimit

      safe_resolve &User.signup_user/2
      middleware RefreshCookie
    end

    @desc "exchanges the code of a sudo login (see sudoLoginInfo) for a short lived sudo token, sent in the x-plural-sudo header"
    field :sudo_callback, :sudo_token do
      middleware Authenticated
      arg :code,     non_null(:string)
      arg :state,    non_null(:string)
      arg :redirect, :string

      safe_resolve &User.sudo_callback/2
    end

    field :oauth_callback, :user do
      middleware AllowJwt
      arg :code,     non_null(:string)
      arg :redirect, :string
      arg :state,    :string

      safe_resolve &User.oauth_callback/2
      middleware RefreshCookie
    end

    field :create_invite, :invite do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :write
      middleware AdminRequired
      middleware Sandboxed
      arg :attributes, non_null(:invite_attributes)

      safe_resolve &User.create_invite/2
    end

    field :create_user, :user do
      middleware Authenticated
      middleware SudoRequired, :grants_admin
      middleware Scope,
        resource: :user,
        action: :write
      middleware AdminRequired
      arg :attributes, non_null(:user_attributes)

      resolve &User.create_user/2
    end

    field :create_service_account, :user do
      middleware Authenticated
      middleware SudoRequired, :grants_admin
      middleware Scope,
        resource: :user,
        action: :write
      middleware AdminRequired
      arg :attributes, non_null(:service_account_attributes)

      resolve &User.create_service_account/2
    end

    field :update_service_account, :user do
      middleware Authenticated
      middleware SudoRequired, :grants_admin
      middleware Scope,
        resource: :user,
        action: :write
      middleware AdminRequired
      arg :id,         non_null(:id)
      arg :attributes, non_null(:service_account_attributes)

      resolve &User.update_service_account/2
    end

    field :update_user, :user do
      middleware Authenticated
      middleware SudoRequired, :grants_admin
      middleware Scope,
        resource: :user,
        action: :write
      middleware Sandboxed
      arg :id, :id
      arg :attributes, non_null(:user_attributes)

      safe_resolve &User.update_user/2
    end

    field :upsert_user, :user do
      middleware Authenticated
      middleware SudoRequired, :grants_admin
      middleware Scope,
        resource: :user,
        action: :write
      middleware AdminRequired
      arg :attributes, non_null(:user_attributes)

      safe_resolve &User.upsert_user/2
    end

    field :delete_user, :user do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :write
      middleware AdminRequired
      arg :id, non_null(:id)

      safe_resolve &User.delete_user/2
    end

    field :impersonate_service_account, :user do
      middleware Authenticated
      middleware AllowJwt
      arg :email, non_null(:string)

      safe_resolve &User.impersonate/2
    end

    field :mark_read, :user do
      middleware Authenticated
      arg :type, :read_type

      safe_resolve &User.mark_read/2
    end

    field :create_group, :group do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :write
      middleware AdminRequired
      middleware Sandboxed
      arg :attributes, non_null(:group_attributes)
      arg :user_ids,   list_of(non_null(:id)), description: "optional list of user ids to add as initial members"

      safe_resolve &User.create_group/2
    end

    field :delete_group, :group do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :write
      middleware AdminRequired
      middleware Sandboxed
      arg :group_id, non_null(:id)

      safe_resolve &User.delete_group/2
    end

    field :update_group, :group do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :write
      middleware AdminRequired
      middleware Sandboxed
      arg :group_id, non_null(:id)
      arg :attributes, non_null(:group_attributes)

      safe_resolve &User.update_group/2
    end

    field :create_group_member, :group_member do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :write
      middleware AdminRequired
      middleware Sandboxed
      arg :group_id, non_null(:id)
      arg :user_id, non_null(:id)

      safe_resolve &User.create_group_member/2
    end

    field :delete_group_member, :group_member do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :write
      middleware AdminRequired
      middleware Sandboxed
      arg :group_id, non_null(:id)
      arg :user_id, non_null(:id)

      safe_resolve &User.delete_group_member/2
    end

    field :create_role, :role, deprecate: "roles are no longer supported, give users and groups access with policy bindings" do
      middleware Deprecated, @roles_deprecated
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :write
      middleware AdminRequired
      middleware Sandboxed
      arg :attributes, non_null(:role_attributes)

      safe_resolve &User.create_role/2
    end

    field :update_role, :role, deprecate: "roles are no longer supported, give users and groups access with policy bindings" do
      middleware Deprecated, @roles_deprecated
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :write
      middleware AdminRequired
      middleware Sandboxed
      arg :id, non_null(:id)
      arg :attributes, non_null(:role_attributes)

      safe_resolve &User.update_role/2
    end

    field :delete_role, :role, deprecate: "roles are no longer supported, give users and groups access with policy bindings" do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :write
      middleware AdminRequired
      middleware Sandboxed
      arg :id, non_null(:id)

      safe_resolve &User.delete_role/2
    end

    field :create_access_token, :access_token do
      middleware Authenticated
      middleware SudoRequired, :session
      arg :scopes, list_of(:scope_attributes)
      arg :expiry, :string, description: "the ttl of the access token, e.g. 1h, 1d, 1w"

      safe_resolve &User.create_access_token/2
    end

    @desc "deletes every access token of the user the management cluster's console controller acts as (console@plural.sh by default), the static credential it used before federation"
    field :remove_root_credentials, :token_wipe do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :write
      middleware AdminRequired

      safe_resolve &User.remove_root_credentials/2
    end

    @desc "deletes every access token in the console, for every user"
    field :wipe_access_tokens, :token_wipe do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :write
      middleware AdminRequired

      safe_resolve &User.wipe_access_tokens/2
    end

    field :create_service_account_token, :access_token do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :write
      middleware AdminRequired
      middleware SudoRequired, :session
      arg :id,     non_null(:id)
      arg :scopes, list_of(:scope_attributes)
      arg :expiry, :string, description: "the ttl of the access token, e.g. 1h, 1d, 1w"

      resolve &User.create_access_token/2
    end

    @desc """
    This deprecates the `createServiceAccountToken` field, allowing for more options, like refreshing the token.
    """
    field :service_account_access_token, :access_token do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :write
      middleware SudoRequired, :session
      arg :id,         non_null(:id)
      arg :refresh,    :boolean, description: "whether to wipe all old tokens for this service account transactionally"
      arg :attributes, non_null(:access_token_attributes)

      resolve &User.create_service_account_token/2
    end

    field :delete_access_token, :access_token do
      middleware Authenticated
      arg :id,    :id
      arg :token, :string

      safe_resolve &User.delete_access_token/2
    end

    field :create_bootstrap_token, :bootstrap_token do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :write
      arg :attributes, non_null(:bootstrap_token_attributes)

      resolve &User.create_bootstrap_token/2
    end

    field :delete_bootstrap_token, :bootstrap_token do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :write
      arg :id, non_null(:id)

      resolve &User.delete_bootstrap_token/2
    end

    field :create_persona, :persona do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :write
      middleware AdminRequired
      arg :attributes, non_null(:persona_attributes)

      resolve &User.create_persona/2
    end

    field :update_persona, :persona do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :write
      middleware AdminRequired
      arg :id,         non_null(:id)
      arg :attributes, non_null(:persona_attributes)

      resolve &User.update_persona/2
    end

    field :delete_persona, :persona do
      middleware Authenticated
      middleware Scope,
        resource: :user,
        action: :write
      middleware AdminRequired
      arg :id, non_null(:id)

      resolve &User.delete_persona/2
    end
  end

  object :user_subscriptions do
    field :notification_delta, :notification_delta do
      config fn _, _ -> {:ok, topic: "notifications"} end
    end
  end
end
