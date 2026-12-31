defmodule Console.Deployments.TemporaryCredentials do
  @moduledoc """
  Just in time kubernetes credentials.

  An admin defines a `TemporaryCredential`: a `plrl:jit:*` group, the clusters it applies to (by project, tags and
  explicit clusters, see `TemporaryCredential.matches?/2`), who can request it, who can approve it, how many approvals
  it needs and how long it lasts.  Operators bind the group with kubernetes rbac.  Nobody can ever be a member of it (see `Console.Schema.Group`), so those bindings are inert until:

    1. a user who can request the credential, and read the cluster, asks for it on one of its clusters, making a
       pending request,
    2. enough approvers, never the requester (unless an admin on a credential allowing it), never a service account
       or the console's own user, approve it in sudo mode (see `Console.Sudo`), and
    3. the requester fetches its jwt, once, in sudo mode unless the credential doesn't require it.  It's the user's
       normal jwt plus the group, the cluster and the request, of type `jit`, which only KAS accepts and only on that
       cluster (see `Console.Guardian`).

  Requests snapshot the credential's group, duration and approvals, and editing a credential cancels its open
  requests, so approvals are always for what the credential says now.  A pending request lapses after a day, and an
  approved one that isn't fetched within an hour.

  Sudo mode takes a person logging in, so by default only people can use a credential.  One with `sudo_required: false`
  is also open to service accounts bound to request it, like a CI job's, though only for a cluster's jwt.  Approving
  always takes a person in sudo mode.
  """
  use Console.Services.Base
  import Console.Deployments.Policies, only: [allow: 3, scoped_to: 3]
  alias Console.Repo
  alias Console.Services.Users
  alias Console.Middleware.SudoRequired
  alias Console.Deployments.Clusters
  alias Console.Schema.{
    User,
    Cluster,
    TemporaryCredential,
    TemporaryCredentialRequest,
    TemporaryCredentialApproval
  }

  @local_cache Console.conf(:local_cache)
  @pending_ttl [hours: 24]
  @fetch_ttl [hours: 1]

  @type credential_resp :: {:ok, TemporaryCredential.t} | Console.error
  @type request_resp :: {:ok, TemporaryCredentialRequest.t} | Console.error
  @type token :: %{token: binary | nil, expires_at: DateTime.t, request: TemporaryCredentialRequest.t}

  @spec get_credential!(binary) :: TemporaryCredential.t
  def get_credential!(id), do: Repo.get!(TemporaryCredential, id)

  @spec get_credential(binary) :: TemporaryCredential.t | nil
  def get_credential(id), do: Repo.get(TemporaryCredential, id)

  @spec get_credential_by_name(binary) :: TemporaryCredential.t | nil
  def get_credential_by_name(name), do: Repo.get_by(TemporaryCredential, name: name)

  @spec get_request!(binary) :: TemporaryCredentialRequest.t
  def get_request!(id), do: Repo.get!(TemporaryCredentialRequest, id)

  @spec get_request_by_external_id(binary) :: TemporaryCredentialRequest.t | nil
  def get_request_by_external_id(id), do: Repo.get_by(TemporaryCredentialRequest, external_id: id)

  @doc """
  Creates or updates a credential by name, admins only.  Its group is created too, and updating it cancels its open
  requests.
  """
  @spec upsert_credential(map, User.t) :: credential_resp
  def upsert_credential(%{name: name} = attrs, %User{} = user) do
    start_transaction()
    # locked, so a request being made can't read the credential mid update, see `create_request/2`
    |> add_operation(:existing, fn _ ->
      case TemporaryCredential.with_lock() |> Repo.get_by(name: name) do
        %TemporaryCredential{} = cred -> {:ok, Repo.preload(cred, [:clusters, :request_bindings, :approve_bindings])}
        nil -> {:ok, nil}
      end
    end)
    |> add_operation(:credential, fn %{existing: existing} ->
      (existing || %TemporaryCredential{})
      |> TemporaryCredential.changeset(attrs)
      |> allow(user, :write)
      |> when_ok(&Repo.insert_or_update/1)
    end)
    |> add_operation(:group, fn %{credential: cred} -> Users.upsert_jit_group(cred.group_name) end)
    |> add_operation(:cancelled, fn
      %{existing: nil} -> {:ok, 0}
      %{credential: cred} -> cancel_open(cred)
    end)
    |> execute(extract: :credential)
    |> audit(:upsert, user)
  end

  @doc "Deletes a credential and its requests, admins only"
  @spec delete_credential(binary, User.t) :: credential_resp
  def delete_credential(id, %User{} = user) do
    get_credential!(id)
    |> allow(user, :write)
    |> when_ok(:delete)
    |> audit(:delete, user)
  end

  @doc """
  Requests a credential, as a user allowed to.  Naming a cluster, one the credential applies to and the user can
  read, also gets its jwt on that cluster once activated, otherwise it only elevates their console permissions
  """
  @spec create_request(map, User.t) :: request_resp
  #
  # The credential is locked while the request is made, so it's never snapshotted mid update: an update either lands
  # first, and the request copies it, or after, and cancels the request along with the credential's other open ones.
  def create_request(%{credential_id: id} = attrs, %User{} = user) do
    cluster_id = attrs[:cluster_id]

    start_transaction()
    |> add_operation(:credential, fn _ ->
      case TemporaryCredential.with_lock() |> Repo.get(id) do
        %TemporaryCredential{} = cred -> {:ok, Repo.preload(cred, [:clusters])}
        nil -> {:error, "not found"}
      end
    end)
    |> add_operation(:allowed, fn %{credential: cred} ->
      with :ok <- can_use(cred, user, cluster_id),
           {:ok, cred} <- allow(cred, user, :request),
           :ok <- requestable_on(cred, cluster_id, user),
        do: {:ok, cred}
    end)
    |> add_operation(:request, fn %{credential: cred} ->
      %TemporaryCredentialRequest{}
      |> TemporaryCredentialRequest.changeset(%{
        credential_id: cred.id,
        user_id: user.id,
        cluster_id: cluster_id,
        reason: attrs[:reason],
        group_name: cred.group_name,
        duration: cred.duration,
        approvals_required: cred.approvals_required,
        pending_expires_at: Timex.now() |> Timex.shift(@pending_ttl)
      })
      |> Repo.insert()
    end)
    |> execute(extract: :request)
    |> audit(:request, user)
  end

  @doc "Approves a pending request, which is approved once it has enough approvals.  Must be in sudo mode"
  @spec approve_request(binary, User.t) :: request_resp
  def approve_request(id, %User{} = user), do: respond(id, user, :approve)

  @doc "Denies a pending request, any approver can.  Must be in sudo mode"
  @spec deny_request(binary, User.t) :: request_resp
  def deny_request(id, %User{} = user), do: respond(id, user, :deny)

  defp respond(id, user, decision) do
    start_transaction()
    |> add_operation(:request, fn _ -> lock_request(id) end)
    |> add_operation(:allowed, fn %{request: req} -> can_respond(req, user) end)
    |> add_operation(:current, fn %{request: req} -> current(req) end)
    |> add_operation(:approval, fn %{request: req} ->
      %TemporaryCredentialApproval{}
      |> TemporaryCredentialApproval.changeset(%{request_id: req.id, user_id: user.id, decision: decision})
      |> Repo.insert()
    end)
    |> add_operation(:updated, fn %{request: req} -> decide(req, decision) end)
    |> execute(extract: :updated)
    |> audit(decision, user)
  end

  defp decide(req, :deny) do
    req
    |> TemporaryCredentialRequest.status_changeset(%{status: :denied})
    |> Repo.update()
  end

  defp decide(%TemporaryCredentialRequest{approvals_required: required} = req, :approve) do
    approvals = TemporaryCredentialApproval.for_request(req.id)
                |> TemporaryCredentialApproval.approved()
                |> Repo.aggregate(:count)

    case approvals >= required do
      true ->
        now = Timex.now()
        req
        |> TemporaryCredentialRequest.status_changeset(%{
          status: :approved,
          approved_at: now,
          approval_expires_at: Timex.shift(now, @fetch_ttl)
        })
        |> Repo.update()
      false -> {:ok, req}
    end
  end

  @doc """
  Activates an approved request, as its requester, once: the request is then fulfilled and never yields another.
  The requester's sessions then carry its group until it expires (see `elevate/1`), and a request naming a cluster
  also returns its jwt there.  Must be in sudo mode, given as `sudo: true`, unless the credential doesn't require it
  """
  @spec fetch_token(binary, User.t, keyword) :: {:ok, token} | Console.error
  def fetch_token(id, %User{} = user, opts \\ []) do
    start_transaction()
    |> add_operation(:request, fn _ -> lock_request(id) end)
    |> add_operation(:allowed, fn %{request: req} -> can_fetch(req, user, opts[:sudo] == true) end)
    |> add_operation(:current, fn %{request: req} -> current(req) end)
    |> add_operation(:fulfilled, fn %{request: req} ->
      now = Timex.now()
      req
      |> TemporaryCredentialRequest.status_changeset(%{
        status: :fulfilled,
        fulfilled_at: now,
        expires_at: Timex.shift(now, seconds: ttl(req))
      })
      |> Repo.update()
    end)
    |> add_operation(:token, fn %{fulfilled: req} -> kubernetes_token(req, user) end)
    |> execute()
    |> case do
      {:ok, %{fulfilled: req, token: token}} ->
        bust(user)
        audit({:ok, req}, :fetch, user)
        {:ok, %{token: token, expires_at: req.expires_at, request: req}}
      err -> err
    end
  end

  defp kubernetes_token(%TemporaryCredentialRequest{cluster_id: cluster_id} = req, user) when is_binary(cluster_id) do
    jit_token(req, user)
  end
  defp kubernetes_token(_, _), do: {:ok, nil}

  defp jit_token(req, user) do
      Console.Guardian.encode_and_sign(user, %{},
        token_type: Console.Guardian.jit_typ(),
        ttl: {ttl(req), :second},
        jit: %{cluster_id: req.cluster_id, group: req.group_name, request_id: req.id}
      )
      |> case do
        {:ok, token, _} -> {:ok, token}
        err -> err
      end
  end

  @doc """
  Cancels an open request, or ends a fulfilled one's console elevation early, as its requester or an admin.  A jwt
  already fetched for kubernetes can't be recalled, it lasts until it expires.
  """
  @spec cancel_request(binary, User.t) :: request_resp
  def cancel_request(id, %User{} = user) do
    start_transaction()
    |> add_operation(:request, fn _ -> lock_request(id) end)
    |> add_operation(:cancelled, fn
      %{request: %TemporaryCredentialRequest{status: s} = req} when s in [:pending, :approved, :fulfilled] ->
        case {req.user_id == user.id, user} do
          {true, _} -> cancel(req)
          {_, %User{roles: %{admin: true}}} -> cancel(req)
          _ -> {:error, "only the requester or an admin can cancel a request"}
        end
      _ -> {:error, "only an open or fulfilled request can be cancelled"}
    end)
    |> execute(extract: :cancelled)
    |> tap(fn
      {:ok, %TemporaryCredentialRequest{id: id, user_id: uid}} ->
        bust(uid)
        @local_cache.delete({:jit_live, id})
      _ -> :ok
    end)
    |> audit(:cancel, user)
  end

  @doc """
  Adds a user's console elevations to their groups: the group of each live, fulfilled request of theirs whose
  credential still grants that group.  The groups carry their expiry (see
  `Console.Schema.Group.live/2`), so they lapse exactly on time wherever the user is held.

  Only interactive sessions are elevated (see `Console.Guardian`), never access tokens, agents or other jwts, and
  never through a database membership.
  """
  @spec elevate(User.t) :: User.t
  def elevate(%User{id: id} = user) do
    case live_elevations(id) do
      [] -> user
      elevations -> add_groups(user, elevations)
    end
  end

  @doc """
  Elevates a user with one request of theirs, if it's still a live console elevation, as workbench jobs started under
  one do (see `Console.Schema.WorkbenchJob`)
  """
  @spec elevate(User.t, binary | nil) :: User.t
  def elevate(%User{id: uid} = user, request_id) when is_binary(request_id) do
    case Enum.filter(fetch_elevations(uid), & &1.elevation.request_id == request_id) do
      [] -> user
      elevations -> add_groups(user, elevations)
    end
  end
  def elevate(user, _), do: user

  @doc "A live console elevation of a user's, by its request, for starting a workbench job under it"
  @spec elevation(User.t, binary) :: Console.Schema.Group.t | nil
  def elevation(%User{groups: groups}, request_id) when is_list(groups) and is_binary(request_id) do
    Console.Schema.Group.live(groups)
    |> Enum.find(&match?(%{elevation: %{request_id: ^request_id}}, &1))
  end
  def elevation(_, _), do: nil

  @doc """
  Whether an elevation's request is still live, fulfilled and unexpired, so one cancelled while a user is held (a
  running workbench job, say) stops counting too, within seconds on other nodes.  See `Console.Schema.Group.live/2`
  """
  @spec live_request?(binary) :: boolean
  def live_request?(id) when is_binary(id) do
    Console.Cache.fetch_or_store(@local_cache, {:jit_live, id}, fn ->
      TemporaryCredentialRequest.for_status(:fulfilled)
      |> TemporaryCredentialRequest.live()
      |> Repo.get(id)
      |> if(do: :live, else: :ended)
    end, ttl: :timer.seconds(10)) == :live
  end

  defp add_groups(%User{} = user, elevations) do
    user = Repo.preload(user, [:groups])
    known = MapSet.new(user.groups, & &1.id)
    %{user | groups: user.groups ++ Enum.reject(elevations, &MapSet.member?(known, &1.id))}
  end

  defp live_elevations(user_id) do
    Console.Cache.fetch_or_store(@local_cache, {:jit_elevations, user_id}, fn -> fetch_elevations(user_id) end,
      ttl: :timer.seconds(30), negative_ttl: :timer.seconds(30))
    |> Kernel.||([])
    |> Console.Schema.Group.live()
  end

  defp fetch_elevations(user_id) do
    TemporaryCredentialRequest.for_user(user_id)
    |> TemporaryCredentialRequest.for_status(:fulfilled)
    |> TemporaryCredentialRequest.live()
    |> Repo.all()
    |> Repo.preload([:credential])
    |> Enum.filter(fn %{credential: cred} = req -> cred.group_name == req.group_name end)
    |> Enum.flat_map(fn req ->
      case Users.get_group_by_name(req.group_name) do
        %Console.Schema.Group{jit: true} = group ->
          [%{group | elevation: %{
            request_id: req.id,
            cluster_id: req.cluster_id,
            kubernetes: not is_nil(req.cluster_id),
            expires_at: req.expires_at
          }}]
        _ -> []
      end
    end)
  end

  defp bust(%User{id: id}), do: bust(id)
  defp bust(id) when is_binary(id), do: @local_cache.delete({:jit_elevations, id})

  @doc "Whether a user may see a request: its requester, admins, and anyone who can approve its credential"
  @spec visible(TemporaryCredentialRequest.t, User.t) :: request_resp
  def visible(%TemporaryCredentialRequest{user_id: id} = req, %User{id: id}), do: {:ok, req}
  def visible(%TemporaryCredentialRequest{} = req, %User{} = user) do
    %{credential: cred} = Repo.preload(req, [:credential])
    case allow(cred, user, :approve) do
      {:ok, _} -> {:ok, req}
      _ -> {:error, "forbidden"}
    end
  end

  @doc "Whether a user could respond to a request right now, for the approval page"
  @spec can_respond?(TemporaryCredentialRequest.t, User.t) :: boolean
  def can_respond?(req, user), do: can_respond(req, user) == {:ok, true}

  defp can_respond(%TemporaryCredentialRequest{status: :pending} = req, %User{} = user) do
    %{credential: cred} = req = Repo.preload(req, [credential: [:approve_bindings]])
    with false <- TemporaryCredentialRequest.expired?(req),
         :ok <- human(user),
         :ok <- not_requester(req, cred, user),
         {:ok, _} <- allow(cred, user, :approve),
         nil <- Repo.get_by(TemporaryCredentialApproval, request_id: req.id, user_id: user.id) do
      {:ok, true}
    else
      true -> {:error, "this request has expired"}
      %TemporaryCredentialApproval{} -> {:error, "you have already responded to this request"}
      {:error, _} = err -> err
    end
  end
  defp can_respond(_, _), do: {:error, "only a pending request can be approved or denied"}

  defp not_requester(%TemporaryCredentialRequest{user_id: id}, cred, %User{id: id} = user) do
    case {cred, user} do
      {%TemporaryCredential{allow_admin_self_approval: true}, %User{roles: %{admin: true}}} -> :ok
      _ -> {:error, "you cannot approve or deny your own request"}
    end
  end
  defp not_requester(_, _, _), do: :ok

  defp can_fetch(%TemporaryCredentialRequest{user_id: id, status: :approved} = req, %User{id: id} = user, sudo) do
    %{credential: cred} = req = Repo.preload(req, [credential: [:clusters, :request_bindings]])
    with false <- TemporaryCredentialRequest.expired?(req),
         :ok <- sudo(cred, sudo),
         :ok <- can_use(cred, user, req.cluster_id),
         {:ok, _} <- allow(cred, user, :request),
         :ok <- requestable_on(cred, req.cluster_id, user) do
      {:ok, true}
    else
      true -> {:error, "this approval has expired, make a new request"}
      {:error, _} = err -> err
    end
  end
  defp can_fetch(%TemporaryCredentialRequest{user_id: id, status: :fulfilled}, %User{id: id}, _),
    do: {:error, "this request's credential has already been fetched"}
  defp can_fetch(%TemporaryCredentialRequest{user_id: id}, %User{id: id}, _),
    do: {:error, "this request hasn't been approved"}
  defp can_fetch(_, _, _), do: {:error, "only the requester can fetch a credential"}

  defp sudo(%TemporaryCredential{sudo_required: false}, _), do: :ok
  defp sudo(_, true), do: :ok
  defp sudo(_, _), do: {:error, SudoRequired.error()}

  # Service accounts can't enter sudo mode, so they can only use a credential that doesn't require it, and only for a
  # cluster's jwt: a console elevation is for interactive sessions, which they don't have.
  defp can_use(%TemporaryCredential{sudo_required: false}, %User{service_account: true}, cluster_id) do
    case cluster_id do
      id when is_binary(id) -> :ok
      _ -> {:error, "service accounts must name a cluster to request a temporary credential for"}
    end
  end
  defp can_use(_, %User{service_account: true}, _),
    do: {:error, "service accounts can only use temporary credentials that don't require sudo mode"}
  defp can_use(_, user, _), do: human(user)

  # service accounts and the console's own user can't approve a credential, and the latter can't request one either
  defp human(%User{service_account: true}), do: {:error, "service accounts cannot approve temporary credentials"}
  defp human(%User{email: email}) do
    case email == Users.console_email() do
      true -> {:error, "the console's own user cannot request or approve temporary credentials"}
      false -> :ok
    end
  end

  # a request naming a cluster needs one the credential applies to that the user can read, one naming none only
  # elevates their console permissions
  defp requestable_on(%TemporaryCredential{} = cred, cluster_id, user) when is_binary(cluster_id) do
    with {:ok, cluster} <- readable_cluster(cluster_id, user),
      do: on_cluster(cred, cluster)
  end
  defp requestable_on(_, _, _), do: :ok

  # rechecked at fetch, since a cluster's tags or project may have changed since it was requested
  defp on_cluster(%TemporaryCredential{} = cred, %Cluster{} = cluster) do
    case TemporaryCredential.matches?(cred, cluster) do
      true -> :ok
      false -> {:error, "this credential can't be used on that cluster"}
    end
  end

  # A request is only ever acted on under the rules it was made with.  Updating a credential cancels its open requests,
  # this makes sure, under the credential's lock, that no request outlived an update with stale rules.
  defp current(%TemporaryCredentialRequest{credential_id: id} = req) do
    case TemporaryCredential.with_lock() |> Repo.get(id) do
      %TemporaryCredential{group_name: g, duration: d, approvals_required: a}
          when g == req.group_name and d == req.duration and a == req.approvals_required -> {:ok, true}
      %TemporaryCredential{} -> {:error, "this credential has changed since it was requested, make a new request"}
      nil -> {:error, "this credential no longer exists"}
    end
  end

  # a temporary credential elevates what a user can do on a cluster they can already see, never grants them one
  defp readable_cluster(cluster_id, user) do
    with %Cluster{} = cluster <- Clusters.get_cluster(cluster_id),
         {:ok, _} <- allow(cluster, scoped_to(user, :cluster, :read), :read) do
      {:ok, Repo.preload(cluster, [:tags])}
    else
      _ -> {:error, "you need read access to this cluster to request a temporary credential for it"}
    end
  end

  defp ttl(%TemporaryCredentialRequest{duration: dur}) do
    max = TemporaryCredential.max_duration()
    case TemporaryCredential.duration_seconds(dur) do
      {:ok, secs} when secs > 0 -> min(secs, max)
      _ -> max
    end
  end

  # Locks are always taken credential first, then request, the order an update of a credential takes them in (it
  # locks the credential, then cancels its open requests), so the two can never deadlock.  A request's credential
  # never changes, so it's safe to read before locking.
  defp lock_request(id) do
    with %TemporaryCredentialRequest{credential_id: cred_id} <- Repo.get(TemporaryCredentialRequest, id),
         %TemporaryCredential{} <- TemporaryCredential.with_lock() |> Repo.get(cred_id),
         %TemporaryCredentialRequest{} = req <- TemporaryCredentialRequest.with_lock() |> Repo.get(id) do
      {:ok, req}
    else
      nil -> {:error, "not found"}
    end
  end

  defp cancel(req) do
    req
    |> TemporaryCredentialRequest.status_changeset(%{status: :cancelled})
    |> Repo.update()
  end

  defp cancel_open(%TemporaryCredential{id: id}) do
    TemporaryCredentialRequest.for_credential(id)
    |> TemporaryCredentialRequest.open()
    |> Repo.update_all(set: [status: :cancelled, updated_at: Timex.now()])
    |> elem(0)
    |> ok()
  end

  defp audit({:ok, resource} = res, action, user) do
    Console.Siem.temporary_credential(action, user, resource)
    res
  end
  defp audit(err, _, _), do: err
end
