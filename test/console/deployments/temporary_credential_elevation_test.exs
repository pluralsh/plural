defmodule Console.Deployments.TemporaryCredentialElevationTest do
  use Console.DataCase, async: true
  alias Console.Deployments.{TemporaryCredentials, Workbenches, Policies, Clusters}
  alias Console.Schema.{Group, TemporaryCredentialRequest, WorkbenchJob}
  alias Console.Services.Users

  # a fulfilled request, naming its cluster if `cluster: true`, its credential's group bound to write that cluster
  defp elevated(attrs \\ []) do
    user = insert(:user)
    {:ok, group} = Users.upsert_jit_group("plrl:jit:#{Console.rand_alphanum(8)}")
    cluster = insert(:cluster, read_bindings: [%{user_id: user.id}], write_bindings: [%{group_id: group.id}])
    cred = insert(:temporary_credential, Keyword.merge([group_name: group.name], Keyword.drop(attrs, [:expires_at, :cluster])))
    insert(:temporary_credential_cluster, credential: cred, cluster: cluster)
    req = insert(:temporary_credential_request,
      credential: cred,
      user: user,
      cluster: if(Keyword.get(attrs, :cluster), do: cluster),
      status: :fulfilled,
      fulfilled_at: Timex.now(),
      expires_at: Keyword.get(attrs, :expires_at, Timex.now() |> Timex.shift(minutes: 30))
    )
    %{user: user, group: group, cluster: cluster, cred: cred, request: req}
  end

  defp session_user(user) do
    {:ok, token, _} = Console.Guardian.encode_and_sign(user, Console.Guardian.session_claims())
    {:ok, user, _} = Console.Guardian.resource_from_token(token)
    user
  end

  describe "requests without a cluster" do
    test "they only elevate the console, and activating returns no jwt" do
      user = insert(:user)
      approver = insert(:user)
      cred = insert(:temporary_credential)
      insert(:policy_binding, policy_id: cred.request_policy_id, user: user)
      insert(:policy_binding, policy_id: cred.approve_policy_id, user: approver)

      {:ok, req} = TemporaryCredentials.create_request(%{credential_id: cred.id}, user)
      refute req.cluster_id

      {:ok, _} = TemporaryCredentials.approve_request(req.id, approver)
      {:ok, %{token: nil, expires_at: %DateTime{}, request: %{status: :fulfilled}}} =
        TemporaryCredentials.fetch_token(req.id, user, sudo: true)
    end

    test "a credential scoped to no clusters can't be requested on one" do
      {:ok, cred} = TemporaryCredentials.upsert_credential(%{
        name: "console-admin",
        group_name: "plrl:jit:console-admin",
        duration: "30m",
        request_bindings: [%{user_id: insert(:user).id}]
      }, admin_user())
      [%{user_id: uid}] = cred.request_bindings
      user = Console.Repo.get!(Console.Schema.User, uid)
      cluster = insert(:cluster, read_bindings: [%{user_id: uid}])

      {:error, msg} = TemporaryCredentials.create_request(%{credential_id: cred.id, cluster_id: cluster.id}, user)
      assert msg =~ "can't be used on that cluster"
      {:ok, _} = TemporaryCredentials.create_request(%{credential_id: cred.id}, user)
    end
  end

  describe "#elevate/1" do
    test "an interactive session carries a live console elevation, with access wherever its group is bound" do
      %{user: user, cluster: cluster, group: group} = elevated()

      refute match?({:ok, _}, Policies.allow(cluster, Console.Services.Rbac.preload(user), :write))

      user = session_user(user)
      assert Enum.any?(user.groups, & &1.id == group.id)
      {:ok, _} = Policies.allow(cluster, user, :write)
    end

    test "other jwts and access tokens are never elevated" do
      %{user: user, group: group} = elevated()

      {:ok, token, _} = Console.Guardian.encode_and_sign(user, %{})
      {:ok, plain, _} = Console.Guardian.resource_from_token(token)
      refute Enum.any?(plain.groups, & &1.id == group.id)

      {:ok, token, _} = Console.Guardian.encode_and_sign(user, Map.merge(Console.Guardian.session_claims(), %{"scopes" => ["cluster.read"]}))
      {:ok, scoped, _} = Console.Guardian.resource_from_token(token)
      refute Enum.any?(scoped.groups, & &1.id == group.id)
    end

    test "a request naming a cluster elevates the console too" do
      %{user: user, group: group} = elevated(cluster: true)
      assert Enum.any?(session_user(user).groups, & &1.id == group.id)
    end

    test "expired or cancelled elevations don't count" do
      %{user: user, group: group} = elevated(expires_at: Timex.now() |> Timex.shift(minutes: -1))
      refute Enum.any?(session_user(user).groups, & &1.id == group.id)

      %{user: user, group: group, request: req} = elevated()
      {:ok, %{status: :cancelled}} = TemporaryCredentials.cancel_request(req.id, user)
      refute Enum.any?(session_user(user).groups, & &1.id == group.id)
    end

    test "an elevation lapses the moment it expires, even on a user held past it" do
      %{user: user, cluster: cluster} = elevated()
      user = session_user(user)
      {:ok, _} = Policies.allow(cluster, user, :write)

      groups = Enum.map(user.groups, fn
        %Group{elevation: %{} = e} = g -> %{g | elevation: %{e | expires_at: Timex.now() |> Timex.shift(seconds: -1)}}
        g -> g
      end)
      refute match?({:ok, _}, Policies.allow(cluster, %{user | groups: groups}, :write))
    end

    test "a credential granting another group since stops elevating" do
      %{user: user, group: group, cred: cred} = elevated()
      cred |> Ecto.Changeset.change(%{group_name: "plrl:jit:other"}) |> Console.Repo.update!()
      refute Enum.any?(session_user(user).groups, & &1.id == group.id)
    end

    test "ending an elevation drops it from a user already holding it, like a running job" do
      %{user: user, cluster: cluster, request: req} = elevated()
      held = session_user(user)
      {:ok, _} = Policies.allow(cluster, held, :write)

      {:ok, _} = TemporaryCredentials.cancel_request(req.id, user)
      refute match?({:ok, _}, Policies.allow(cluster, held, :write))
    end

    test "an elevation never makes anyone a requester or approver" do
      %{user: user, group: group} = elevated()
      other = insert(:temporary_credential)
      insert(:policy_binding, policy_id: other.approve_policy_id, group_id: group.id)

      refute match?({:ok, _}, Policies.allow(other, session_user(user), :approve))
    end
  end

  describe "jit groups and roles" do
    test "the db refuses binding a jit group to a role" do
      {:ok, group} = Users.upsert_jit_group("plrl:jit:sneaky")
      role = insert(:role)

      {:error, %Ecto.Changeset{} = cs} =
        %Console.Schema.RoleBinding{}
        |> Console.Schema.RoleBinding.changeset(%{role_id: role.id, group_id: group.id})
        |> Console.Repo.insert()
      assert cs.errors[:group_id]
    end
  end

  describe "workbench jobs" do
    test "a job started elevated runs under that request, and can't be without one" do
      %{user: user, request: req} = elevated()
      workbench = insert(:workbench, read_bindings: [%{user_id: user.id}])

      {:error, _} = Workbenches.create_workbench_job(%{prompt: "fix it", elevation_id: req.id}, workbench, Console.Services.Rbac.preload(user))
      {:error, _} = Workbenches.create_workbench_job(%{prompt: "fix it", elevation_id: elevated().request.id}, workbench, session_user(user))

      {:ok, job} = Workbenches.create_workbench_job(%{prompt: "fix it", elevation_id: req.id}, workbench, session_user(user))
      assert job.elevation_id == req.id

      {:ok, job} = Workbenches.create_workbench_job(%{prompt: "look"}, workbench, session_user(user))
      refute job.elevation_id
    end

    test "a job's elevation only ever elevates its own user, while it's live" do
      %{user: user, request: req, group: group} = elevated()
      elevated = TemporaryCredentials.elevate(Console.Services.Rbac.preload(user), req.id)
      assert Enum.any?(elevated.groups, & &1.id == group.id)

      other = insert(:user)
      refute Enum.any?(TemporaryCredentials.elevate(Console.Services.Rbac.preload(other), req.id).groups, & &1.id == group.id)

      req |> TemporaryCredentialRequest.status_changeset(%{status: :cancelled}) |> Console.Repo.update!()
      refute Enum.any?(TemporaryCredentials.elevate(Console.Services.Rbac.preload(user), req.id).groups, & &1.id == group.id)
    end

    test "someone else following up a job drops its elevation" do
      %{user: user, request: req} = elevated()
      other = insert(:user)
      workbench = insert(:workbench, read_bindings: [%{user_id: user.id}], write_bindings: [%{user_id: other.id}])
      job = insert(:workbench_job, user: user, workbench: workbench, status: :successful, elevation_id: req.id)

      {:ok, _} = Workbenches.create_message(%{prompt: "mine now"}, job.id, other)
      refute Console.Repo.get!(WorkbenchJob, job.id).elevation_id
    end
  end

  describe "kubernetes through the console" do
    test "an elevation naming a cluster reaches it with a jit jwt, other clusters without its group" do
      %{user: user, cluster: cluster, group: group, request: req} = elevated(cluster: true)
      user = session_user(user)

      %Kazan.Server{auth: %{token: "plrl:" <> rest}} = Clusters.control_plane(cluster, user)
      [_, token] = String.split(rest, ":", parts: 2)
      {:ok, claims} = Console.Guardian.decode_and_verify(token)
      assert claims["typ"] == Console.Guardian.jit_typ()
      assert claims["plrl.jit"] == req.id
      assert group.name in claims["groups"]

      %Kazan.Server{auth: %{token: "plrl:" <> rest}} = Clusters.control_plane(insert(:cluster), user)
      [_, token] = String.split(rest, ":", parts: 2)
      {:ok, claims} = Console.Guardian.decode_and_verify(token)
      refute claims["typ"] == Console.Guardian.jit_typ()
      refute group.name in (claims["groups"] || [])
    end
  end
end
