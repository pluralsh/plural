defmodule Console.Deployments.TemporaryCredentialsTest do
  use Console.DataCase, async: true
  alias Console.Deployments.TemporaryCredentials
  alias Console.Schema.{Group, TemporaryCredentialRequest}
  alias Console.Services.Users

  defp credential(attrs \\ []) do
    requester = insert(:user)
    cluster = insert(:cluster, read_bindings: [%{user_id: requester.id}])
    approver = insert(:user)
    cred = insert(:temporary_credential, attrs)
    insert(:temporary_credential_cluster, credential: cred, cluster: cluster)
    insert(:policy_binding, policy_id: cred.request_policy_id, user: requester)
    insert(:policy_binding, policy_id: cred.approve_policy_id, user: approver)
    %{cred: cred, cluster: cluster, requester: requester, approver: approver}
  end

  defp approved_request(attrs \\ []) do
    %{cred: cred, cluster: cluster, requester: requester} = ctx = credential(attrs)
    req = insert(:temporary_credential_request,
      credential: cred,
      cluster: cluster,
      user: requester,
      group_name: cred.group_name,
      status: :approved,
      approved_at: Timex.now(),
      approval_expires_at: Timex.now() |> Timex.shift(minutes: 30)
    )
    Map.put(ctx, :request, req)
  end

  describe "#upsert_credential/2" do
    test "admins can create a credential, and its group, which is a jit group" do
      cluster = insert(:cluster)
      user = insert(:user)

      {:ok, cred} = TemporaryCredentials.upsert_credential(%{
        name: "prod-admin",
        description: "break glass",
        group_name: "plrl:jit:prod-admin",
        duration: "30m",
        approvals_required: 2,
        clusters: [%{cluster_id: cluster.id}],
        request_bindings: [%{user_id: user.id}],
        approve_bindings: [%{user_id: insert(:user).id}]
      }, admin_user())

      assert cred.name == "prod-admin"
      assert cred.approvals_required == 2
      assert [%{cluster_id: cid}] = cred.clusters
      assert cid == cluster.id

      %Group{jit: true} = Users.get_group_by_name("plrl:jit:prod-admin")
    end

    test "non admins cannot create credentials" do
      user = insert(:user)
      {:error, _} = TemporaryCredentials.upsert_credential(%{
        name: "prod-admin",
        group_name: "plrl:jit:prod-admin",
        duration: "30m"
      }, user)
    end

    test "the group must be a jit group" do
      {:error, %Ecto.Changeset{} = cs} = TemporaryCredentials.upsert_credential(%{
        name: "prod-admin",
        group_name: "sre",
        duration: "30m"
      }, admin_user())

      assert cs.errors[:group_name]
    end

    test "the duration cannot exceed the max" do
      {:error, %Ecto.Changeset{} = cs} = TemporaryCredentials.upsert_credential(%{
        name: "prod-admin",
        group_name: "plrl:jit:prod-admin",
        duration: "2h"
      }, admin_user())

      assert cs.errors[:duration]
    end

    test "updating a credential cancels its open requests" do
      %{cred: cred} = ctx = credential()
      pending = insert(:temporary_credential_request, credential: cred, status: :pending)
      approved = insert(:temporary_credential_request, credential: cred, status: :approved)
      fulfilled = insert(:temporary_credential_request, credential: cred, status: :fulfilled)

      {:ok, _} = TemporaryCredentials.upsert_credential(%{
        name: cred.name,
        group_name: cred.group_name,
        duration: "15m",
        clusters: [%{cluster_id: ctx.cluster.id}]
      }, admin_user())

      assert refetch(pending).status == :cancelled
      assert refetch(approved).status == :cancelled
      assert refetch(fulfilled).status == :fulfilled
    end
  end

  describe "#create_request/2" do
    test "a user bound to request it can request a credential on its clusters" do
      %{cred: cred, cluster: cluster, requester: requester} = credential(duration: "20m", approvals_required: 2)

      {:ok, req} = TemporaryCredentials.create_request(%{
        credential_id: cred.id,
        cluster_id: cluster.id,
        reason: "incident"
      }, requester)

      assert req.status == :pending
      assert req.user_id == requester.id
      assert req.group_name == cred.group_name
      assert req.duration == "20m"
      assert req.approvals_required == 2
      assert byte_size(req.external_id) >= 43
      assert req.pending_expires_at
    end

    test "it cannot be requested on another cluster" do
      %{cred: cred, requester: requester} = credential()
      {:error, _} = TemporaryCredentials.create_request(%{
        credential_id: cred.id,
        cluster_id: insert(:cluster).id
      }, requester)
    end

    test "users who can't read the cluster cannot request it" do
      %{cred: cred} = credential()
      user = insert(:user)
      insert(:policy_binding, policy_id: cred.request_policy_id, user: user)
      cluster = insert(:cluster)
      insert(:temporary_credential_cluster, credential: cred, cluster: cluster)

      {:error, msg} = TemporaryCredentials.create_request(%{credential_id: cred.id, cluster_id: cluster.id}, user)
      assert msg =~ "read access"
    end

    test "users who aren't bound cannot request it" do
      %{cred: cred, cluster: cluster} = credential()
      {:error, _} = TemporaryCredentials.create_request(%{
        credential_id: cred.id,
        cluster_id: cluster.id
      }, insert(:user))
    end

    test "service accounts cannot request it" do
      %{cred: cred, cluster: cluster} = credential()
      sa = insert(:user, service_account: true)
      insert(:policy_binding, policy_id: cred.request_policy_id, user: sa)

      {:error, _} = TemporaryCredentials.create_request(%{
        credential_id: cred.id,
        cluster_id: cluster.id
      }, sa)
    end

    test "service accounts can request one that doesn't require sudo mode, for a cluster" do
      %{cred: cred} = credential(sudo_required: false)
      sa = insert(:user, service_account: true)
      insert(:policy_binding, policy_id: cred.request_policy_id, user: sa)
      cluster = insert(:cluster, read_bindings: [%{user_id: sa.id}])
      insert(:temporary_credential_cluster, credential: cred, cluster: cluster)

      {:ok, req} = TemporaryCredentials.create_request(%{credential_id: cred.id, cluster_id: cluster.id}, sa)
      assert req.status == :pending

      {:error, msg} = TemporaryCredentials.create_request(%{credential_id: cred.id}, sa)
      assert msg =~ "must name a cluster"

      # nor do they get to skip the credential's bindings
      other = insert(:user, service_account: true)
      {:error, _} = TemporaryCredentials.create_request(%{credential_id: cred.id, cluster_id: cluster.id}, other)
    end

    test "the console user can never request it" do
      %{cred: cred, cluster: cluster} = credential(sudo_required: false)
      console = insert(:user, email: Users.console_email(), roles: %{admin: true})

      {:error, _} = TemporaryCredentials.create_request(%{credential_id: cred.id, cluster_id: cluster.id}, console)
    end

    test "a credential scoped by project and tags can be requested on matching clusters only" do
      project = insert(:project)
      requester = insert(:user)
      cred = insert(:temporary_credential, project: project, tags: %{"tier" => "prod"})
      insert(:policy_binding, policy_id: cred.request_policy_id, user: requester)

      cluster = fn attrs ->
        c = insert(:cluster, Keyword.merge([read_bindings: [%{user_id: requester.id}]], Keyword.delete(attrs, :tier)))
        insert(:tag, cluster: c, name: "tier", value: Keyword.get(attrs, :tier, "prod"))
        c
      end

      ok = cluster.(project: project)
      other_project = cluster.(project: insert(:project))
      other_tag = cluster.(project: project, tier: "dev")

      {:ok, _} = TemporaryCredentials.create_request(%{credential_id: cred.id, cluster_id: ok.id}, requester)
      for c <- [other_project, other_tag] do
        {:error, msg} = TemporaryCredentials.create_request(%{credential_id: cred.id, cluster_id: c.id}, requester)
        assert msg =~ "can't be used on that cluster"
      end
    end

    test "explicit clusters filter down what the project allows" do
      project = insert(:project)
      %{cred: cred, cluster: cluster, requester: requester} = credential(project: project)
      Console.Repo.update!(Ecto.Changeset.change(cluster, project_id: project.id))
      other = insert(:cluster, project: project, read_bindings: [%{user_id: requester.id}])

      {:ok, _} = TemporaryCredentials.create_request(%{credential_id: cred.id, cluster_id: cluster.id}, requester)
      {:error, _} = TemporaryCredentials.create_request(%{credential_id: cred.id, cluster_id: other.id}, requester)
    end
  end

  describe "scoping" do
    test "a credential without any selector applies to no cluster, only the console" do
      user = insert(:user)
      cluster = insert(:cluster, read_bindings: [%{user_id: user.id}]) |> Console.Repo.preload([:tags])
      cred = insert(:temporary_credential)
      insert(:policy_binding, policy_id: cred.request_policy_id, user: user)

      assert Console.Schema.TemporaryCredential.for_cluster(cluster) |> Console.Repo.all() == []
      refute Console.Schema.TemporaryCredential.matches?(Console.Repo.preload(cred, [:clusters]), cluster)
      {:error, _} = TemporaryCredentials.create_request(%{credential_id: cred.id, cluster_id: cluster.id}, user)
    end

    test "for_cluster/2 agrees with matches?/2" do
      project = insert(:project)
      cluster = insert(:cluster, project: project)
      insert(:tag, cluster: cluster, name: "tier", value: "prod")
      insert(:tag, cluster: cluster, name: "region", value: "us")
      other = insert(:cluster, project: project)

      by_project = insert(:temporary_credential, project: project)
      by_tags = insert(:temporary_credential, tags: %{"tier" => "prod", "region" => "us"})
      explicit = insert(:temporary_credential, project: project)
      insert(:temporary_credential_cluster, credential: explicit, cluster: cluster)
      wrong_tags = insert(:temporary_credential, tags: %{"tier" => "dev"})
      wrong_project = insert(:temporary_credential, project: insert(:project))
      elsewhere = insert(:temporary_credential, project: project)
      insert(:temporary_credential_cluster, credential: elsewhere, cluster: other)

      cluster = Console.Repo.preload(cluster, [:tags])
      ids = Console.Schema.TemporaryCredential.for_cluster(cluster)
            |> Console.Repo.all()
            |> ids_equal([by_project, by_tags, explicit])

      assert ids
      for cred <- [by_project, by_tags, explicit, wrong_tags, wrong_project, elsewhere] do
        cred = Console.Repo.preload(cred, [:clusters])
        assert Console.Schema.TemporaryCredential.matches?(cred, cluster) == Enum.member?([by_project.id, by_tags.id, explicit.id], cred.id)
      end
    end
  end

  describe "#approve_request/2" do
    test "an approver can approve a request" do
      %{cred: cred, cluster: cluster, requester: requester, approver: approver} = credential()
      req = insert(:temporary_credential_request, credential: cred, cluster: cluster, user: requester)

      {:ok, approved} = TemporaryCredentials.approve_request(req.id, approver)

      assert approved.status == :approved
      assert approved.approved_at
      assert approved.approval_expires_at
    end

    test "it needs as many distinct approvals as required" do
      %{cred: cred, cluster: cluster, requester: requester, approver: approver} = credential(approvals_required: 2)
      other = insert(:user)
      insert(:policy_binding, policy_id: cred.approve_policy_id, user: other)
      req = insert(:temporary_credential_request, credential: cred, cluster: cluster, user: requester)

      {:ok, pending} = TemporaryCredentials.approve_request(req.id, approver)
      assert pending.status == :pending

      {:error, _} = TemporaryCredentials.approve_request(req.id, approver)

      {:ok, approved} = TemporaryCredentials.approve_request(req.id, other)
      assert approved.status == :approved
    end

    test "the requester cannot approve their own request, even as an approver" do
      %{cred: cred, cluster: cluster, requester: requester} = credential()
      insert(:policy_binding, policy_id: cred.approve_policy_id, user: requester)
      req = insert(:temporary_credential_request, credential: cred, cluster: cluster, user: requester)

      {:error, _} = TemporaryCredentials.approve_request(req.id, requester)
    end

    test "admins can only approve their own request if the credential allows it" do
      admin = admin_user()
      %{cred: cred, cluster: cluster} = credential()
      req = insert(:temporary_credential_request, credential: cred, cluster: cluster, user: admin)
      {:error, _} = TemporaryCredentials.approve_request(req.id, admin)

      %{cred: cred, cluster: cluster} = credential(allow_admin_self_approval: true)
      req = insert(:temporary_credential_request, credential: cred, cluster: cluster, user: admin)
      {:ok, %{status: :approved}} = TemporaryCredentials.approve_request(req.id, admin)
    end

    test "non admins can never approve their own request" do
      %{cred: cred, cluster: cluster, requester: requester} = credential(allow_admin_self_approval: true)
      insert(:policy_binding, policy_id: cred.approve_policy_id, user: requester)
      req = insert(:temporary_credential_request, credential: cred, cluster: cluster, user: requester)

      {:error, _} = TemporaryCredentials.approve_request(req.id, requester)
    end

    test "service accounts and the console user cannot approve, even as admins" do
      %{cred: cred, cluster: cluster, requester: requester} = credential()
      req = insert(:temporary_credential_request, credential: cred, cluster: cluster, user: requester)

      sa = insert(:user, service_account: true, roles: %{admin: true})
      {:error, _} = TemporaryCredentials.approve_request(req.id, sa)

      %{cred: cred, cluster: cluster, requester: requester} = credential(sudo_required: false)
      req = insert(:temporary_credential_request, credential: cred, cluster: cluster, user: requester)
      {:error, _} = TemporaryCredentials.approve_request(req.id, sa)

      console = insert(:user, email: Users.console_email(), roles: %{admin: true})
      {:error, _} = TemporaryCredentials.approve_request(req.id, console)
    end

    test "users who can't approve the credential cannot approve" do
      %{cred: cred, cluster: cluster, requester: requester} = credential()
      req = insert(:temporary_credential_request, credential: cred, cluster: cluster, user: requester)

      {:error, _} = TemporaryCredentials.approve_request(req.id, insert(:user))
    end

    test "expired or already decided requests cannot be approved" do
      %{cred: cred, cluster: cluster, requester: requester, approver: approver} = credential()
      expired = insert(:temporary_credential_request,
        credential: cred,
        cluster: cluster,
        user: requester,
        pending_expires_at: Timex.now() |> Timex.shift(minutes: -1)
      )
      {:error, _} = TemporaryCredentials.approve_request(expired.id, approver)

      denied = insert(:temporary_credential_request, credential: cred, cluster: cluster, user: requester, status: :denied)
      {:error, _} = TemporaryCredentials.approve_request(denied.id, approver)
    end
  end

  describe "#deny_request/2" do
    test "an approver can deny a request" do
      %{cred: cred, cluster: cluster, requester: requester, approver: approver} = credential()
      req = insert(:temporary_credential_request, credential: cred, cluster: cluster, user: requester)

      {:ok, denied} = TemporaryCredentials.deny_request(req.id, approver)
      assert denied.status == :denied
    end
  end

  describe "#fetch_token/2" do
    test "the requester can fetch the jwt of an approved request exactly once" do
      %{request: req, requester: requester, cluster: cluster, cred: cred} = approved_request()
      group = insert(:group)
      insert(:group_member, group: group, user: requester)

      {:ok, %{token: token, expires_at: exp, request: fulfilled}} = TemporaryCredentials.fetch_token(req.id, requester, sudo: true)

      assert fulfilled.status == :fulfilled
      assert fulfilled.expires_at
      assert DateTime.diff(exp, DateTime.utc_now()) <= 30 * 60

      {:ok, claims} = Console.Guardian.decode_and_verify(token)
      assert claims["typ"] == "jit"
      assert claims["sub"] == "user:#{requester.id}"
      assert claims["plrl.cluster"] == cluster.id
      assert claims["plrl.jit"] == req.id
      assert cred.group_name in claims["groups"]
      assert group.name in claims["groups"]

      # never a console login
      {:error, _} = Console.Guardian.resource_from_token(token)
      assert Console.authed_user(token) == :error

      {:error, _} = TemporaryCredentials.fetch_token(req.id, requester, sudo: true)
    end

    test "it needs sudo mode unless the credential doesn't require it" do
      %{request: req, requester: requester} = approved_request()
      {:error, msg} = TemporaryCredentials.fetch_token(req.id, requester)
      assert msg == Console.Middleware.SudoRequired.error()
      assert refetch(req).status == :approved

      %{request: req, requester: requester} = approved_request(sudo_required: false)
      {:ok, %{token: token}} = TemporaryCredentials.fetch_token(req.id, requester)
      assert is_binary(token)
    end

    test "a service account can fetch it only while sudo mode isn't required" do
      sa = insert(:user, service_account: true)
      %{cred: cred} = credential(sudo_required: false)
      insert(:policy_binding, policy_id: cred.request_policy_id, user: sa)
      cluster = insert(:cluster, read_bindings: [%{user_id: sa.id}])
      insert(:temporary_credential_cluster, credential: cred, cluster: cluster)
      req = insert(:temporary_credential_request,
        credential: cred,
        cluster: cluster,
        user: sa,
        status: :approved,
        approval_expires_at: Timex.now() |> Timex.shift(minutes: 30)
      )

      Ecto.Changeset.change(cred, %{sudo_required: true}) |> Console.Repo.update!()
      {:error, _} = TemporaryCredentials.fetch_token(req.id, sa, sudo: true)

      Console.Repo.get!(Console.Schema.TemporaryCredential, cred.id)
      |> Ecto.Changeset.change(%{sudo_required: false})
      |> Console.Repo.update!()
      {:ok, %{token: token}} = TemporaryCredentials.fetch_token(req.id, sa)
      {:ok, claims} = Console.Guardian.decode_and_verify(token)
      assert claims["plrl.cluster"] == cluster.id
      assert cred.group_name in claims["groups"]
    end

    test "only the requester can fetch it" do
      %{request: req, approver: approver} = approved_request()
      {:error, _} = TemporaryCredentials.fetch_token(req.id, approver, sudo: true)
      {:error, _} = TemporaryCredentials.fetch_token(req.id, admin_user(), sudo: true)
    end

    test "a pending request cannot be fetched" do
      %{cred: cred, cluster: cluster, requester: requester} = credential()
      req = insert(:temporary_credential_request, credential: cred, cluster: cluster, user: requester)

      {:error, _} = TemporaryCredentials.fetch_token(req.id, requester, sudo: true)
    end

    test "a lapsed approval cannot be fetched" do
      %{request: req, requester: requester} = approved_request()
      {:ok, req} = TemporaryCredentialRequest.status_changeset(req, %{approval_expires_at: Timex.now() |> Timex.shift(minutes: -1)})
                   |> Console.Repo.update()

      {:error, _} = TemporaryCredentials.fetch_token(req.id, requester, sudo: true)
    end

    test "a request whose credential changed under it cannot be fetched or approved" do
      %{request: req, requester: requester, cred: cred} = approved_request()
      Ecto.Changeset.change(cred, %{approvals_required: 3}) |> Console.Repo.update!()

      {:error, msg} = TemporaryCredentials.fetch_token(req.id, requester, sudo: true)
      assert msg =~ "changed"

      %{cred: cred, cluster: cluster, requester: requester, approver: approver} = credential()
      req = insert(:temporary_credential_request, credential: cred, cluster: cluster, user: requester, group_name: cred.group_name)
      Ecto.Changeset.change(cred, %{group_name: "plrl:jit:other"}) |> Console.Repo.update!()

      {:error, _} = TemporaryCredentials.approve_request(req.id, approver)
    end

    test "a requester who lost read access to the cluster cannot fetch it" do
      %{request: req, requester: requester, cluster: cluster} = approved_request()
      Console.Repo.delete_all(Console.Schema.PolicyBinding.__schema__(:query) |> Ecto.Query.where(policy_id: ^cluster.read_policy_id))

      {:error, _} = TemporaryCredentials.fetch_token(req.id, requester, sudo: true)
    end

    test "a cluster that stopped matching the credential's tags cannot fetch it" do
      %{request: req, requester: requester, cluster: cluster} = approved_request(tags: %{"tier" => "prod"})
      tag = insert(:tag, cluster: cluster, name: "tier", value: "prod")
      # the credential still lists the cluster explicitly, but tags narrow it too
      Console.Repo.delete!(tag)

      {:error, msg} = TemporaryCredentials.fetch_token(req.id, requester, sudo: true)
      assert msg =~ "can't be used on that cluster"
    end

    test "a requester who lost their binding cannot fetch it" do
      %{request: req, requester: requester, cred: cred} = approved_request()
      Console.Repo.delete_all(Console.Schema.PolicyBinding.__schema__(:query) |> Ecto.Query.where(policy_id: ^cred.request_policy_id))

      {:error, _} = TemporaryCredentials.fetch_token(req.id, requester, sudo: true)
    end
  end

  describe "#cancel_request/2" do
    test "the requester can cancel their request, others can't" do
      %{cred: cred, cluster: cluster, requester: requester, approver: approver} = credential()
      req = insert(:temporary_credential_request, credential: cred, cluster: cluster, user: requester)

      {:error, _} = TemporaryCredentials.cancel_request(req.id, approver)
      {:ok, %{status: :cancelled}} = TemporaryCredentials.cancel_request(req.id, requester)
    end
  end

  describe "request lifecycle" do
    test "live requests are open and unlapsed, or fulfilled with an unexpired credential" do
      past = Timex.now() |> Timex.shift(minutes: -5)
      future = Timex.now() |> Timex.shift(minutes: 5)
      live = [
        insert(:temporary_credential_request, status: :pending, pending_expires_at: future),
        insert(:temporary_credential_request, status: :approved, approval_expires_at: future),
        insert(:temporary_credential_request, status: :fulfilled, expires_at: future)
      ]
      insert(:temporary_credential_request, status: :pending, pending_expires_at: past)
      insert(:temporary_credential_request, status: :approved, approval_expires_at: past)
      insert(:temporary_credential_request, status: :fulfilled, expires_at: past)
      insert(:temporary_credential_request, status: :denied)
      insert(:temporary_credential_request, status: :cancelled)

      TemporaryCredentialRequest.live()
      |> Console.Repo.all()
      |> ids_equal(live)
    end

    test "the cron prunes requests finished for over a week, and nothing live" do
      old = Timex.now() |> Timex.shift(days: -8)
      future = Timex.now() |> Timex.shift(minutes: 5)
      pruned = [
        insert(:temporary_credential_request, status: :denied, updated_at: old),
        insert(:temporary_credential_request, status: :fulfilled, expires_at: old, updated_at: old),
        insert(:temporary_credential_request, status: :pending, pending_expires_at: old, updated_at: old)
      ]
      kept = [
        insert(:temporary_credential_request, status: :denied),
        insert(:temporary_credential_request, status: :pending, pending_expires_at: future, updated_at: old)
      ]

      Console.Deployments.Cron.prune_temporary_credential_requests()

      for r <- pruned, do: refute refetch(r)
      for r <- kept, do: assert refetch(r)
    end
  end

  describe "jit groups" do
    test "they can never have members, whatever path tries" do
      group = insert(:group, name: "plrl:jit:admins", jit: true)
      user = insert(:user)
      {:error, "temporary credential groups cannot have members"} = Users.create_group_member(%{user_id: user.id}, group.id)

      # the db refuses it too, with plain constraints
      {:error, %Ecto.Changeset{} = cs} =
        %Console.Schema.GroupMember{}
        |> Console.Schema.GroupMember.changeset(%{group_id: group.id, user_id: user.id})
        |> Console.Repo.insert()
      assert cs.errors[:group_id]

      assert_raise Postgrex.Error, fn ->
        Console.Repo.insert_all(Console.Schema.GroupMember, [%{
          id: Ecto.UUID.generate(), group_id: group.id, user_id: user.id,
          inserted_at: DateTime.utc_now(), updated_at: DateTime.utc_now()
        }])
      end
    end

    test "a group with members or role bindings can't become a jit group, even bypassing the api" do
      member = insert(:group_member)
      {:error, %Ecto.Changeset{}} =
        member.group |> Ecto.Changeset.change(%{jit: true, name: "plrl:jit:sneaky"}) |> Group.changeset(%{}) |> Console.Repo.update()

      binding = insert(:role_binding, group: insert(:group), user: nil)
      {:error, _} = Users.update_group(%{name: "plrl:jit:sneaky"}, binding.group_id)
      assert_raise Postgrex.Error, fn ->
        Console.Repo.update_all(Ecto.Query.where(Group, id: ^binding.group_id), set: [jit: true, name: "plrl:jit:sneaky"])
      end
    end

    test "roles can't be bound to jit groups" do
      {:ok, group} = Users.upsert_jit_group("plrl:jit:admins")
      {:error, _} = Users.create_role(%{name: "jit-admin", repositories: ["*"], permissions: %{read: true}, role_bindings: [%{group_id: group.id}]})
    end

    test "jit groups are only made by temporary credentials, and are always jit groups" do
      {:error, _} = Users.create_group(%{name: "plrl:jit:sre"})
      {:ok, %Group{jit: true}} = Users.upsert_jit_group("plrl:jit:sre")
      {:error, _} = Users.upsert_jit_group("sre")
      {:ok, %Group{jit: false}} = Users.create_group(%{name: "sre"})
    end

    test "jit groups can't be renamed or deleted by hand" do
      {:ok, group} = Users.upsert_jit_group("plrl:jit:sre")
      {:error, _} = Users.update_group(%{name: "sre", description: "mine now"}, group.id)
      {:error, _} = Users.update_group(%{description: "mine now"}, group.id)
      {:error, _} = Users.delete_group(group.id)
      assert refetch(group)
    end

    test "the db still refuses a global jit group, whatever path makes it" do
      {:error, _} = %Group{} |> Group.changeset(%{name: "plrl:jit:everyone", global: true}) |> Console.Repo.insert()
    end

    test "a group with members can't be renamed to a jit group" do
      member = insert(:group_member)
      {:error, _} = Users.update_group(%{name: "plrl:jit:sneaky"}, member.group_id)
    end

    test "oidc logins never join a jit group" do
      insert(:group, name: "plrl:jit:admins", jit: true)

      {:ok, user} = Users.bootstrap_user(%{
        "email" => "jit@example.com",
        "sub" => "jit-user",
        "name" => "jit",
        "groups" => ["plrl:jit:admins", "plrl:jit:new", "engineers"]
      })

      %{groups: groups} = Console.Repo.preload(user, [:groups], force: true)
      assert Enum.map(groups, & &1.name) == ["engineers"]
      refute Users.get_group_by_name("plrl:jit:new")
    end

    test "normal jwts never carry jit claims, whatever they're given" do
      user = insert(:user)
      {:ok, token, _} = Console.Guardian.encode_and_sign(user, %{
        "groups" => ["plrl:jit:admins"],
        "plrl.cluster" => Ecto.UUID.generate(),
        "plrl.jit" => Ecto.UUID.generate()
      })

      {:ok, claims} = Console.Guardian.decode_and_verify(token)
      refute claims["plrl.cluster"]
      refute claims["plrl.jit"]
      refute "plrl:jit:admins" in claims["groups"]

      {:error, _} = Console.Guardian.encode_and_sign(user, %{}, token_type: "jit")
    end
  end
end
