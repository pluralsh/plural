defmodule GraphQl.Schema.User do
  use GraphQl.Schema.Base
  alias Core.Schema
  alias GraphQl.ShellLoader
  alias GraphQl.Resolvers.{
    User,
    Payments,
    Account,
    Mfa
  }
  alias GraphQl.Middleware.{Authenticated, AllowJwt, RateLimit, Differentiate, CheckOrigin, Captcha}

  ecto_enum :notification_type, Schema.Notification.Type
  ecto_enum :reset_token_type, Schema.ResetToken.Type
  ecto_enum :login_method, Schema.User.LoginMethod
  ecto_enum :mfa_device_type, Schema.MfaDevice.Type

  @desc "what a session must still do before it can use the api"
  enum :auth_gate do
    value :verify_email, description: "confirm the email address on the account"
    value :setup_mfa, description: "register an mfa device"
    value :challenge_mfa, description: "complete the second factor for a session that signed in through a provider"
  end
  ecto_enum :user_event_status, Schema.UserEvent.Status
  ecto_enum :onboarding_state, Schema.User.OnboardingStatus
  ecto_enum :onboarding_checklist_state, Schema.User.OnboardingChecklistStatus
  enum_from_list :external_oidc_provider, Core.Services.Users, :oidc_providers, []

  input_object :user_attributes do
    field :name,                 :string
    field :email,                :string
    field :password,             :string
    field :avatar,               :upload_or_url
    field :onboarding,           :onboarding_state
    field :onboarding_checklist, :onboarding_checklist_attributes
    field :login_method,         :login_method
    field :roles,                :roles_attributes
    field :confirm,              :string
    field :group_ids,            list_of(non_null(:id))
  end

  input_object :roles_attributes do
    field :admin, :boolean
  end

  input_object :onboarding_checklist_attributes do
    field :status,    :onboarding_checklist_state
    field :dismissed, :boolean
  end

  input_object :publisher_attributes do
    field :name,        :string
    field :description, :string
    field :avatar,      :upload_or_url
    field :phone,       :string
    field :address,     :address_attributes
    field :community,   :community_attributes
  end

  input_object :address_attributes do
    field :name,    :string
    field :line1,   non_null(:string)
    field :line2,   :string
    field :city,    non_null(:string)
    field :state,   :string
    field :country, non_null(:string)
    field :zip,     non_null(:string)
  end

  input_object :webhook_attributes do
    field :url, non_null(:string)
  end

  input_object :reset_token_attributes do
    field :type,  non_null(:reset_token_type)
    field :email, :string
  end

  input_object :reset_token_realization do
    field :password, :string
  end

  input_object :public_key_attributes do
    field :name,    non_null(:string)
    field :content, non_null(:string)
  end

  input_object :user_event_attributes do
    field :event,  non_null(:string)
    field :data,   :string
    field :status, :user_event_status
  end

  input_object :key_backup_attributes do
    field :name,         non_null(:string)
    field :repositories, list_of(:string)
    field :key,          non_null(:string)
  end

  input_object :trust_relationship_attributes do
    field :issuer, non_null(:string)
    field :trust,  non_null(:string)
    field :scopes, list_of(non_null(:string))
  end

  object :user do
    field :id,                   non_null(:id)
    field :name,                 non_null(:string)
    field :email,                non_null(:string)
    field :phone,                :string
    field :address,              :address
    field :login_method,         :login_method
    field :onboarding,           :onboarding_state
    field :onboarding_checklist, :onboarding_checklist
    field :default_queue_id,     :id
    field :service_account,      :boolean
    field :email_confirmed,      :boolean
    field :email_confirm_by,     :datetime
    field :provider,             :provider
    field :roles,                :roles

    @desc "what this session must still complete before it can use the api, null when it is unrestricted"
    field :gate, :auth_gate, resolve: fn
      %{gate: gate}, _, _ when gate not in [:ok, nil] -> {:ok, gate}
      _, _, _ -> {:ok, nil}
    end

    @desc "whether you have registered an mfa device, only visible for yourself"
    field :mfa_enabled, :boolean, resolve: fn
      %{id: id, mfa_enabled: enabled}, _, %{context: %{current_user: %{id: id}}} -> {:ok, !!enabled}
      _, _, _ -> {:ok, nil}
    end

    @desc "the mfa devices registered to you, only visible for yourself"
    field :mfa_devices, list_of(:mfa_device), resolve: fn
      %{id: id} = user, _, %{context: %{current_user: %{id: id}}} -> {:ok, Core.Services.Mfa.list_devices(user)}
      _, _, _ -> {:ok, nil}
    end

    @desc "the groups attached to this user, only fetch this when querying an individual user"
    field :groups,           list_of(:group), resolve: dataloader(User)

    @desc "the roles attached to this user, only fetch this when querying an individual user"
    field :bound_roles,      list_of(:role), resolve: fn
      user, _, _ -> {:ok, Core.Schema.User.roles(user)}
    end

    field :publisher,            :publisher, resolve: dataloader(User)
    field :account,              non_null(:account), resolve: dataloader(Account)
    field :impersonation_policy, :impersonation_policy, resolve: dataloader(User)
    field :trust_relationships,  list_of(:oidc_trust_relationship), resolve: dataloader(User)
    field :invites, list_of(:invite), resolve: dataloader(Account)

    field :jwt, :string, resolve: fn
      %{jwt: jwt}, _, _ when is_binary(jwt) -> {:ok, jwt}
      %{jwt: jwt}, _, %{context: %{allow_jwt: true}} -> {:ok, jwt}
      _, _, _ -> {:error, "forbidden"}
    end

    field :refresh_token, :refresh_token

    field :intercom_id, :string, resolve: fn
      %{id: id} = user, _, %{context: %{current_user: %{id: id}}} ->
        {:ok, Schema.User.intercom_id(user)}
      _, _, _ -> {:error, "you can only read your own intercom id"}
    end

    field :has_installations, :boolean, resolve: fn
      user, _, _ -> {:ok, Core.Services.Users.has_installations?(user)}
    end

    field :demoing, :boolean, resolve: fn
      user, _, _ -> {:ok, Core.Services.Users.demoing?(user)}
    end

    field :has_shell, :boolean, resolve: fn
      %{id: id}, _, %{context: %{loader: loader}} ->
        manual_dataloader(loader, ShellLoader, :ids, id)
    end

    field :avatar, :string, resolve: fn
      user, _, _ -> {:ok, Core.Storage.url({user.avatar, user}, :original)}
    end

    field :background_color, :string, resolve: fn
      user, _, _ -> {:ok, User.background_color(user)}
    end

    @desc "If a user has reached the demo project usage limit."
    field :demoed, :boolean, resolve: fn
      user, _, _ -> {:ok, Core.Services.Users.demoed?(user)}
    end

    connection field :cards, node_type: :card do
      resolve &Payments.list_cards/3
    end

    timestamps()
  end

  object :roles do
    field :admin, :boolean
  end

  object :onboarding_checklist do
    field :status,    :onboarding_checklist_state
    field :dismissed, :boolean
  end

  object :impersonation_policy do
    field :id, non_null(:id)
    field :bindings, list_of(:impersonation_policy_binding), resolve: dataloader(User)

    timestamps()
  end

  object :impersonation_policy_binding do
    field :id,    non_null(:id)
    field :user,  :user, resolve: dataloader(User)
    field :group, :group, resolve: dataloader(Account)

    timestamps()
  end

  object :address do
    field :name,    :string
    field :line1,   :string
    field :line2,   :string
    field :city,    :string
    field :state,   :string
    field :country, :string
    field :zip,     :string
  end

  object :oidc_trust_relationship do
    field :id,     non_null(:id)
    field :issuer, non_null(:string)
    field :trust,  non_null(:string)
    field :scopes, list_of(non_null(:string))

    timestamps()
  end

  @desc "an api scope an access token can be restricted to"
  enum :access_token_scope_api do
    value :cluster_ping, as: "cluster.ping", description: "only the apis a console needs to provision a cloud instance and ping it (account, console instances, cluster pings, ai usage)"
  end

  input_object :access_token_scope_attributes do
    field :api, non_null(:access_token_scope_api)
  end

  object :access_token_scope do
    field :api, :string
  end

  object :persisted_token do
    field :id,    :id
    field :token, :string,
      description: "the plaintext token, only available in the response of the mutation that created it since tokens are hashed at rest",
      resolve: fn
        %{plain_token: token}, _, _ when is_binary(token) -> {:ok, token}
        _, _, _ -> {:ok, nil}
      end
    field :scopes, list_of(:access_token_scope), description: "the apis this token is restricted to, unrestricted if empty"

    connection field :audits, node_type: :persisted_token_audit do
      middleware Differentiate, feature: :audit
      resolve &User.list_token_audits/2
    end

    field :metrics, list_of(:geo_metric) do
      middleware Differentiate, feature: :audit
      resolve &User.audit_metrics/2
    end

    timestamps()
  end

  object :persisted_token_audit do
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

  object :publisher do
    field :id,                 :id
    field :name,               non_null(:string)
    field :description,        :string
    field :billing_account_id, :string
    field :phone,              :string
    field :address,            :address
    field :community,          :community

    field :owner,  :user, resolve: dataloader(User)

    field :avatar, :string, resolve: fn
      publisher, _, _ -> {:ok, Core.Storage.url({publisher.avatar, publisher}, :original)}
    end

    field :background_color, :string, resolve: fn
      publisher, _, _ -> {:ok, User.background_color(publisher)}
    end

    field :repositories, list_of(:repository) do
      resolve fn publisher, _, %{context: %{loader: loader}} ->
        manual_dataloader(
          loader, User, {:many, Core.Schema.Publisher}, repositories: publisher)
      end
    end

    timestamps()
  end

  object :webhook do
    field :id,     :id
    field :url,    :string
    field :secret, :string
    field :user,   :user, resolve: dataloader(User)

    timestamps()
  end

  object :webhook_response do
    field :status_code, non_null(:integer)
    field :body,        :string
    field :headers,     :map
  end

  object :reset_token do
    field :id,          non_null(:id)
    field :external_id, non_null(:id)
    field :type,        non_null(:reset_token_type)
    field :user,        non_null(:user), resolve: dataloader(User)
    field :email,       non_null(:string)

    timestamps()
  end

  object :public_key do
    field :id,      non_null(:id)
    field :name,    non_null(:string)
    field :content, non_null(:string)
    field :digest,  non_null(:string)
    field :user,    non_null(:user), resolve: dataloader(User)

    timestamps()
  end

  object :eab_credential do
    field :id,       non_null(:id)
    field :cluster,  non_null(:string)
    field :provider, non_null(:provider)
    field :key_id,   non_null(:string)
    field :hmac_key, non_null(:string)

    timestamps()
  end

  object :login_method_response do
    field :login_method,  non_null(:login_method)
    field :token,         :string, deprecate: "passwordless logins complete in the browser that opens the emailed link"
    field :authorize_url, :string
  end

  object :device_login do
    field :login_url,    non_null(:string)
    field :device_token, non_null(:string)
  end

  @desc "a device login waiting for the current user's approval, with where it was requested from"
  object :device_login_request do
    field :ip,      :string
    field :country, :string
    field :city,    :string

    timestamps()
  end

  object :key_backup do
    field :id,           non_null(:id)
    field :name,         non_null(:string)
    field :repositories, list_of(non_null(:string))
    field :digest,       non_null(:string)

    field :value, non_null(:string), resolve: fn
      backup, _, _ -> Core.Services.Encryption.fetch(backup)
    end

    field :user, non_null(:user), resolve: dataloader(User)

    timestamps()
  end

  connection node_type: :user
  connection node_type: :publisher
  connection node_type: :webhook
  connection node_type: :persisted_token
  connection node_type: :public_key
  object :refresh_token do
    field :id,    non_null(:id)
    field :token, non_null(:string), description: "the token to use to request a refresh, only returned when it is created since tokens are hashed at rest",
      resolve: fn
        %{plain_token: token}, _, _ when is_binary(token) -> {:ok, token}
        _, _, _ -> {:error, "refresh tokens can only be read when they are created"}
      end

    timestamps()
  end

  connection node_type: :persisted_token_audit
  connection node_type: :key_backup

  object :mfa_device do
    field :id,           non_null(:id)
    field :type,         non_null(:mfa_device_type)
    field :name,         :string
    field :last_used_at, :datetime

    timestamps()
  end

  @desc "a pending login that still needs a second factor, only handed out after a valid password"
  object :mfa_login_challenge do
    field :id,       non_null(:id)
    field :devices,  non_null(list_of(non_null(:mfa_device))), description: "the registered devices that can answer this challenge, empty if the user has no mfa set up"
    field :webauthn, :string, description: "json public key credential request options for navigator.credentials.get, if the user has a security key"
  end

  object :totp_enrollment do
    field :device, non_null(:mfa_device)
    field :secret, non_null(:string), description: "the base32 shared secret, for manual entry"
    field :uri,    non_null(:string), description: "the otpauth uri to render as a qr code"
  end

  object :webauthn_registration do
    field :id,      non_null(:id)
    field :options, non_null(:string), description: "json public key credential creation options for navigator.credentials.create"
  end

  input_object :mfa_proof_attributes do
    field :code,               :string, description: "a totp code"
    field :credential_id,      :string, description: "base64url encoded webauthn assertion fields"
    field :authenticator_data, :string
    field :signature,          :string
    field :client_data_json,   :string
  end

  input_object :webauthn_registration_attributes do
    field :challenge_id,       non_null(:id)
    field :name,               :string
    field :attestation_object, non_null(:string), description: "base64url encoded"
    field :client_data_json,   non_null(:string), description: "base64url encoded"
  end

  object :user_queries do
    field :me, :user do
      meta gate: :all
      middleware Authenticated, :external
      meta scopes: ~w(cluster.ping)
      resolve fn _, %{context: %{current_user: user}} -> {:ok, user} end
    end

    @desc "opens an mfa challenge for a session that signed in through a provider and still owes a second factor"
    field :mfa_challenge, :mfa_login_challenge do
      middleware Authenticated
      middleware RateLimit, limit: 10, time: 60_000
      meta gate: [:challenge_mfa]

      safe_resolve &Mfa.challenge/2
    end

    field :refresh, :user do
      meta gate: :all
      middleware AllowJwt
      arg :token, non_null(:string)

      resolve &User.refresh/2
    end

    field :user, :user do
      middleware Authenticated
      arg :id, non_null(:id)

      safe_resolve &User.resolve_user/2
    end

    field :login_method, :login_method_response do
      meta gate: :all
      middleware RateLimit, limit: 10, time: 60_000
      arg :email, non_null(:string)
      arg :host,  :string

      resolve &User.login_method/2
    end

    field :reset_token, :reset_token do
      meta gate: :all
      middleware RateLimit, limit: 10, time: 60_000
      arg :id, non_null(:id)
      safe_resolve &User.resolve_reset_token/2
    end

    field :device_login_request, :device_login_request do
      middleware Authenticated
      arg :device_token, non_null(:string)

      safe_resolve &User.resolve_device_login_request/2
    end

    connection field :tokens, node_type: :persisted_token do
      middleware Authenticated
      resolve &User.list_tokens/2
    end

    field :token, :persisted_token do
      middleware Authenticated
      arg :id, non_null(:id)

      resolve &User.resolve_token/2
    end

    field :publisher, :publisher do
      middleware Authenticated
      arg :id, :id

      resolve &User.resolve_publisher/2
    end

    connection field :users, node_type: :user do
      middleware Authenticated, :external
      arg :q, :string
      arg :service_account, :boolean
      arg :all, :boolean

      resolve &User.list_users/2
    end

    connection field :search_users, node_type: :user do
      middleware Authenticated
      arg :incident_id, non_null(:id)
      arg :q,           non_null(:string)

      resolve &User.search_users/2
    end

    connection field :publishers, node_type: :publisher do
      arg :account_id,  :id
      arg :publishable, :boolean

      resolve &User.list_publishers/2
    end

    connection field :webhooks, node_type: :webhook do
      middleware Authenticated

      resolve &User.list_webhooks/2
    end

    connection field :public_keys, node_type: :public_key do
      middleware Authenticated
      arg :emails, list_of(:string)

      resolve &User.list_keys/2
    end

    field :eab_credential, :eab_credential do
      middleware Authenticated
      arg :cluster,  non_null(:string)
      arg :provider, non_null(:provider)

      resolve &User.get_eab_key/2
    end

    field :eab_credentials, list_of(:eab_credential) do
      middleware Authenticated

      resolve &User.list_eab_keys/2
    end

    connection field :key_backups, node_type: :key_backup do
      middleware Authenticated

      resolve &User.list_key_backups/2
    end

    field :key_backup, :key_backup do
      middleware Authenticated
      arg :name, non_null(:string)

      safe_resolve &User.fetch_key_backup/2
    end

    field :oidc_token, :string do
      arg :provider, non_null(:external_oidc_provider)
      arg :id_token, non_null(:string)
      arg :email,    non_null(:string)

      safe_resolve &User.oidc_token/2
    end
  end

  object :user_mutations do
    @desc "first step of a password login, returns the mfa devices that can complete it once the password is verified"
    field :start_login, :mfa_login_challenge do
      meta gate: :all
      middleware RateLimit, limit: 10, time: 60_000
      middleware CheckOrigin

      arg :email,    non_null(:string)
      arg :password, non_null(:string)
      arg :captcha,  non_null(:string)

      middleware Captcha

      safe_resolve &Mfa.start_login/2
    end

    @desc "final step of a login, answers the challenge from startLogin or mfaChallenge and returns the user with a jwt"
    field :complete_login, :user do
      meta gate: :all
      middleware AllowJwt
      middleware RateLimit, limit: 10, time: 60_000
      middleware CheckOrigin

      arg :challenge_id, non_null(:id)
      arg :proof,        :mfa_proof_attributes

      safe_resolve &Mfa.complete_login/2
    end

    @desc "sends the current user another email verification link"
    field :resend_email_verification, :boolean do
      middleware Authenticated
      middleware RateLimit, limit: 5, time: 60_000
      meta gate: [:verify_email]

      safe_resolve &Mfa.resend_verification/2
    end

    field :create_totp_device, :totp_enrollment do
      middleware Authenticated
      middleware RateLimit, limit: 10, time: 60_000
      meta gate: [:setup_mfa]
      arg :name, :string

      safe_resolve &Mfa.create_totp/2
    end

    field :confirm_totp_device, :mfa_device do
      middleware Authenticated
      middleware RateLimit, limit: 10, time: 60_000
      meta gate: [:setup_mfa]
      arg :id,   non_null(:id)
      arg :code, non_null(:string)

      safe_resolve &Mfa.confirm_totp/2
    end

    field :begin_webauthn_registration, :webauthn_registration do
      middleware Authenticated
      middleware RateLimit, limit: 10, time: 60_000
      meta gate: [:setup_mfa]

      safe_resolve &Mfa.begin_webauthn/2
    end

    field :finish_webauthn_registration, :mfa_device do
      middleware Authenticated
      middleware RateLimit, limit: 10, time: 60_000
      meta gate: [:setup_mfa]
      arg :attributes, non_null(:webauthn_registration_attributes)

      safe_resolve &Mfa.finish_webauthn/2
    end

    field :delete_mfa_device, :mfa_device do
      middleware Authenticated
      meta gate: [:setup_mfa]
      arg :id, non_null(:id)

      safe_resolve &Mfa.delete_device/2
    end

    field :login, :user do
      meta gate: :all
      middleware AllowJwt
      middleware RateLimit, limit: 10, time: 60_000
      middleware CheckOrigin

      arg :email,        non_null(:string)
      arg :password,     non_null(:string)
      arg :device_token, :string, deprecate: "device logins are approved with approveDeviceLogin"
      arg :captcha,      non_null(:string)

      middleware Captcha

      safe_resolve &User.login_user/2
    end

    field :logout, :user do
      meta gate: :all
      middleware Authenticated

      safe_resolve &User.logout/2
    end

    field :device_login, :device_login do
      middleware RateLimit, limit: 5, time: 60_000

      resolve &User.device_login/2
    end

    @desc "grants a pending device login (eg the plural cli) a session as the current user"
    field :approve_device_login, :boolean do
      middleware Authenticated
      middleware RateLimit, limit: 10, time: 60_000
      arg :device_token, non_null(:string)

      safe_resolve &User.approve_device_login/2
    end

    field :passwordless_login, :user do
      meta gate: :all
      middleware AllowJwt
      middleware RateLimit, limit: 30, time: 60_000
      arg :token, non_null(:string)

      resolve &User.passwordless_login/2
    end

    field :login_token, :user do
      meta gate: :all
      middleware AllowJwt
      middleware RateLimit, limit: 30, time: 60_000
      arg :token, non_null(:string)
      arg :device_token, :string, deprecate: "device logins are approved with approveDeviceLogin"

      resolve &User.poll_login_token/2
    end

    field :external_token, :string do
      middleware Authenticated
      resolve fn _, %{context: %{current_user: user}} ->
        {:ok, token, _} = Core.Guardian.encode_and_sign(user, %{"external" => true})
        {:ok, token}
      end
    end

    field :create_reset_token, :boolean do
      meta gate: :all
      middleware RateLimit, limit: 5, time: 60_000
      arg :attributes, non_null(:reset_token_attributes)

      safe_resolve &User.create_reset_token/2
    end

    field :realize_reset_token, :boolean do
      meta gate: :all
      middleware RateLimit, limit: 5, time: 60_000
      arg :id, non_null(:id)
      arg :attributes, non_null(:reset_token_realization)

      safe_resolve &User.realize_reset_token/2
    end

    field :create_token, :persisted_token do
      middleware Authenticated
      middleware RateLimit, limit: 5, time: 60_000
      arg :scopes, list_of(:access_token_scope_attributes), description: "restricts the token to these apis, unrestricted if omitted"

      safe_resolve &User.create_token/2
    end

    field :delete_token, :persisted_token do
      middleware Authenticated
      arg :id, non_null(:id)

      safe_resolve &User.delete_token/2
    end

    field :signup, :user do
      meta gate: :all
      middleware GraphQl.Middleware.AllowJwt
      middleware RateLimit, limit: 5, time: 60_000
      middleware CheckOrigin

      arg :invite_id,    :string
      arg :attributes,   non_null(:user_attributes)
      arg :account,      :account_attributes
      arg :device_token, :string, deprecate: "device logins are approved with approveDeviceLogin"

      safe_resolve &User.signup_user/2
    end

    field :update_user, :user do
      middleware Authenticated
      middleware RateLimit, limit: 10, time: 60_000
      arg :id,         :id
      arg :attributes, non_null(:user_attributes)

      safe_resolve &User.update_user/2
    end

    field :delete_user, :user do
      middleware Authenticated
      arg :id, non_null(:id)

      safe_resolve &User.delete_user/2
    end

    field :create_publisher, :publisher do
      middleware Authenticated
      arg :attributes, non_null(:publisher_attributes)

      safe_resolve &User.create_publisher/2
    end

    field :create_webhook, :webhook do
      middleware Authenticated
      arg :attributes, non_null(:webhook_attributes)

      safe_resolve &User.create_webhook/2
    end

    field :ping_webhook, :webhook_response do
      middleware Authenticated
      arg :id,   non_null(:id)
      arg :repo, non_null(:string)
      arg :message, :string

      safe_resolve &User.ping_webhook/2
    end

    field :update_publisher, :publisher do
      middleware Authenticated
      arg :attributes, non_null(:publisher_attributes)

      safe_resolve &User.update_publisher/2
    end

    field :create_public_key, :public_key do
      middleware Authenticated
      arg :attributes, non_null(:public_key_attributes)

      safe_resolve &User.create_public_key/2
    end

    field :delete_public_key, :public_key do
      middleware Authenticated
      arg :id, non_null(:id)

      safe_resolve &User.delete_public_key/2
    end

    field :delete_eab_key, :eab_credential do
      middleware Authenticated
      arg :id,       :id
      arg :cluster,  :string
      arg :provider, :provider

      safe_resolve &User.delete_eab_key/2
    end

    field :create_user_event, :boolean do
      middleware Authenticated
      arg :attributes, non_null(:user_event_attributes)

      safe_resolve &User.create_event/2
    end

    field :destroy_cluster, :boolean do
      middleware Authenticated
      arg :name, non_null(:string)
      arg :provider, non_null(:provider)
      arg :domain, non_null(:string)

      safe_resolve &User.destroy_cluster/2
    end

    field :create_key_backup, :key_backup do
      middleware Authenticated
      arg :attributes, non_null(:key_backup_attributes)

      safe_resolve &User.create_key_backup/2
    end

    field :delete_key_backup, :key_backup do
      middleware Authenticated
      arg :name, non_null(:string)

      safe_resolve &User.delete_key_backup/2
    end

    field :create_trust_relationship, :oidc_trust_relationship do
      middleware Authenticated
      arg :attributes, non_null(:trust_relationship_attributes)

      safe_resolve &User.create_trust_relationship/2
    end

    field :delete_trust_relationship, :oidc_trust_relationship do
      middleware Authenticated
      arg :id, non_null(:id)

      safe_resolve &User.delete_trust_relationship/2
    end
  end
end
