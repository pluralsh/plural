defmodule Console.GraphQl.Deployments.TemporaryCredential do
  use Console.GraphQl.Schema.Base
  alias Console.GraphQl.Resolvers.{Deployments, User}
  alias Console.Schema.{TemporaryCredentialRequest, TemporaryCredentialApproval}

  ecto_enum :temporary_credential_request_status, TemporaryCredentialRequest.Status
  ecto_enum :temporary_credential_decision, TemporaryCredentialApproval.Decision

  @desc "A just in time kubernetes credential users can request, see TemporaryCredential in the docs"
  input_object :temporary_credential_attributes do
    field :name,                      non_null(:string)
    field :description,               :string
    field :group_name,                non_null(:string), description: "the group the credential's jwt carries, must be named plrl:jit:{name}"
    field :duration,                  non_null(:string), description: "how long a fetched credential lasts, eg 30m, at most the console's CONSOLE_JIT_MAX_DURATION (1h by default)"
    field :approvals_required,        :integer, description: "how many distinct approvers must approve a request, 1 by default"
    field :allow_admin_self_approval, :boolean, description: "whether an admin may approve their own request, false by default"
    field :sudo_required,             :boolean, description: "whether activating an approved request needs sudo mode, true by default.  Without it service accounts, eg a CI job's, can request and activate this credential too.  Approving always needs it"
    field :project_id,                :id, description: "only clusters in this project can use this credential"
    field :tags,                      :json, description: "only clusters with all of these tags (a map of name to value) can use this credential"
    field :clusters,                  list_of(:temporary_credential_cluster_attributes), description: "only these clusters, within the project and tags if set, can use this credential.  At least one of project, tags or clusters is required"
    field :request_bindings,          list_of(:policy_binding_attributes), description: "users and groups who can request this credential"
    field :approve_bindings,          list_of(:policy_binding_attributes), description: "users and groups who can approve requests of this credential"
  end

  input_object :temporary_credential_cluster_attributes do
    field :cluster_id, non_null(:id)
  end

  input_object :temporary_credential_request_attributes do
    field :credential_id, non_null(:id)
    field :cluster_id,    :id, description: "a cluster you need its jwt on, one the credential applies to, leave empty to only elevate your console permissions"
    field :reason,        :string, description: "why you need this credential, shown to approvers"
  end

  object :temporary_credential do
    field :id,                        non_null(:id)
    field :name,                      non_null(:string)
    field :description,               :string
    field :group_name,                non_null(:string)
    field :duration,                  non_null(:string)
    field :approvals_required,        non_null(:integer)
    field :allow_admin_self_approval, :boolean
    field :sudo_required,             non_null(:boolean), description: "whether activating an approved request needs sudo mode, service accounts can only use credentials that don't"
    field :tags,                      :map, description: "only clusters with all of these tags can use this credential"

    field :project_id,       :id, description: "only clusters in this project can use this credential"
    field :project,          :project, resolve: dataloader(Deployments, args: %{readable: true}),
      description: "only clusters in this project can use this credential, shown if you can read the project"
    field :clusters,         list_of(:temporary_credential_cluster), resolve: dataloader(Deployments),
      description: "only these clusters, within the project and tags if set, can use this credential"
    field :request_bindings, list_of(:policy_binding), resolve: dataloader(Deployments)
    field :approve_bindings, list_of(:policy_binding), resolve: dataloader(Deployments)

    field :can_request, :boolean, description: "whether you can request this credential", resolve: fn
      cred, _, %{context: %{current_user: user}} -> Deployments.temporary_credential_allowed(cred, user, :request)
    end
    field :can_approve, :boolean, description: "whether you can approve requests of this credential", resolve: fn
      cred, _, %{context: %{current_user: user}} -> Deployments.temporary_credential_allowed(cred, user, :approve)
    end

    timestamps()
  end

  object :temporary_credential_cluster do
    field :id,      non_null(:id)
    field :cluster, :cluster, resolve: dataloader(Deployments, args: %{readable: true}),
      description: "the cluster, if you can read it"
  end

  object :temporary_credential_request do
    field :id,                  non_null(:id)
    field :external_id,         non_null(:string), description: "the high entropy id of this request's approval link"
    field :reason,              :string
    field :status,              non_null(:temporary_credential_request_status)
    field :group_name,          non_null(:string)
    field :duration,            non_null(:string)
    field :approvals_required,  non_null(:integer)
    field :pending_expires_at,  :datetime, description: "when this request lapses if it isn't approved"
    field :approved_at,         :datetime
    field :approval_expires_at, :datetime, description: "when this approval lapses if its credential isn't fetched"
    field :fulfilled_at,        :datetime
    field :expires_at,          :datetime, description: "when the fetched credential expires"
    field :expired,             non_null(:boolean), description: "whether this request's current step has lapsed",
      resolve: fn req, _, _ -> {:ok, TemporaryCredentialRequest.expired?(req)} end

    field :credential, :temporary_credential, resolve: dataloader(Deployments)
    field :cluster_id, :id, description: "the cluster this request also gets a jwt on, if it names one"
    field :cluster,    :cluster, resolve: dataloader(Deployments, args: %{readable: true}),
      description: "the cluster this request is for, if you can read it"
    field :user,       :user, resolve: dataloader(User)
    field :approvals,  list_of(:temporary_credential_approval), resolve: dataloader(Deployments)

    field :can_respond, :boolean, description: "whether you can approve or deny this request now", resolve: fn
      req, _, %{context: %{current_user: user}} ->
        {:ok, Console.Deployments.TemporaryCredentials.can_respond?(req, user)}
    end

    timestamps()
  end

  object :temporary_credential_approval do
    field :id,       non_null(:id)
    field :decision, non_null(:temporary_credential_decision)
    field :user,     :user, resolve: dataloader(User)

    timestamps()
  end

  @desc "a temporary credential's jwt, only ever returned once"
  object :temporary_credential_token do
    field :token,      :string, description: "the jwt, use it against KAS as you would your own, for requests naming a cluster"
    field :expires_at, non_null(:datetime)
    field :request,    non_null(:temporary_credential_request)
  end

  connection node_type: :temporary_credential
  connection node_type: :temporary_credential_request

  object :temporary_credential_queries do
    @desc "temporary credentials you can request or approve"
    connection field :temporary_credentials, node_type: :temporary_credential do
      middleware Authenticated
      arg :q,          :string
      arg :cluster_id,  :id, description: "only credentials usable on this cluster, none if you can't read it"
      arg :requestable, :boolean, description: "only credentials you can request"

      resolve &Deployments.list_temporary_credentials/2
    end

    field :temporary_credential, :temporary_credential do
      middleware Authenticated
      middleware Scope,
        resource: :temporary_credential,
        action: :read
      arg :id,   :id
      arg :name, :string

      resolve &Deployments.resolve_temporary_credential/2
    end

    @desc "a request, by id or by the external id of its approval link, visible to its requester and approvers"
    field :temporary_credential_request, :temporary_credential_request do
      middleware Authenticated
      middleware Scope,
        resource: :temporary_credential,
        action: :read
      arg :id,          :id
      arg :external_id, :string

      resolve &Deployments.resolve_temporary_credential_request/2
    end

    @desc "your own requests, or with approvable, the requests you can approve"
    connection field :temporary_credential_requests, node_type: :temporary_credential_request do
      middleware Authenticated
      arg :approvable,    :boolean
      arg :credential_id, :id
      arg :cluster_id,    :id
      arg :status,        :temporary_credential_request_status
      arg :live,          :boolean, description: "only requests still waiting on approval or fetching, or with an unexpired credential"

      resolve &Deployments.list_temporary_credential_requests/2
    end
  end

  object :temporary_credential_mutations do
    @desc "creates or updates a temporary credential by name, admins only.  Updating one cancels its open requests"
    field :upsert_temporary_credential, :temporary_credential do
      middleware Authenticated
      middleware Scope,
        resource: :settings,
        action: :write
      middleware AdminRequired
      arg :attributes, non_null(:temporary_credential_attributes)

      safe_resolve &Deployments.upsert_temporary_credential/2
    end

    field :delete_temporary_credential, :temporary_credential do
      middleware Authenticated
      middleware Scope,
        resource: :settings,
        action: :write
      middleware AdminRequired
      arg :id, non_null(:id)

      safe_resolve &Deployments.delete_temporary_credential/2
    end

    field :create_temporary_credential_request, :temporary_credential_request do
      middleware Authenticated
      middleware Scope,
        resource: :temporary_credential,
        action: :write
      arg :attributes, non_null(:temporary_credential_request_attributes)

      safe_resolve &Deployments.create_temporary_credential_request/2
    end

    @desc "approves a request, needs sudo mode"
    field :approve_temporary_credential_request, :temporary_credential_request do
      middleware Authenticated
      middleware SudoRequired
      arg :id, non_null(:id)

      safe_resolve &Deployments.approve_temporary_credential_request/2
    end

    @desc "denies a request, needs sudo mode"
    field :deny_temporary_credential_request, :temporary_credential_request do
      middleware Authenticated
      middleware SudoRequired
      arg :id, non_null(:id)

      safe_resolve &Deployments.deny_temporary_credential_request/2
    end

    field :cancel_temporary_credential_request, :temporary_credential_request do
      middleware Authenticated
      arg :id, non_null(:id)

      safe_resolve &Deployments.cancel_temporary_credential_request/2
    end

    @desc "activates an approved request, once, as its requester: elevates your console sessions while it lasts, and returns its jwt if it names a cluster.  Needs sudo mode, unless the credential doesn't require it"
    field :fetch_temporary_credential, :temporary_credential_token do
      middleware Authenticated
      middleware Scope,
        resource: :temporary_credential,
        action: :write
      arg :id, non_null(:id)

      safe_resolve &Deployments.fetch_temporary_credential/2
    end
  end
end
