defmodule Console.GraphQl.Deployments.TemporaryCredentialMutationsTest do
  use Console.DataCase, async: true

  defp setup_request(status \\ :pending, attrs \\ []) do
    requester = insert(:user)
    cluster = insert(:cluster, read_bindings: [%{user_id: requester.id}])
    approver = insert(:user)
    cred = insert(:temporary_credential, attrs)
    insert(:temporary_credential_cluster, credential: cred, cluster: cluster)
    insert(:policy_binding, policy_id: cred.request_policy_id, user: requester)
    insert(:policy_binding, policy_id: cred.approve_policy_id, user: approver)
    req = insert(:temporary_credential_request,
      credential: cred,
      cluster: cluster,
      user: requester,
      group_name: cred.group_name,
      status: status,
      approval_expires_at: Timex.now() |> Timex.shift(minutes: 30)
    )
    %{cred: cred, cluster: cluster, requester: requester, approver: approver, request: req}
  end

  describe "upsertTemporaryCredential" do
    test "admins can upsert credentials" do
      cluster = insert(:cluster)
      {:ok, %{data: %{"upsertTemporaryCredential" => cred}}} = run_query("""
        mutation Upsert($attrs: TemporaryCredentialAttributes!) {
          upsertTemporaryCredential(attributes: $attrs) {
            id name groupName duration approvalsRequired
            clusters { cluster { id } }
          }
        }
      """, %{"attrs" => %{
        "name" => "prod",
        "groupName" => "plrl:jit:prod",
        "duration" => "1h",
        "clusters" => [%{"clusterId" => cluster.id}]
      }}, %{current_user: admin_user()})

      assert cred["groupName"] == "plrl:jit:prod"
      assert [%{"cluster" => %{"id" => id}}] = cred["clusters"]
      assert id == cluster.id
    end

    test "tags are sent json encoded, as the console and go clients do" do
      {:ok, %{data: %{"upsertTemporaryCredential" => cred}}} = run_query("""
        mutation Upsert($attrs: TemporaryCredentialAttributes!) {
          upsertTemporaryCredential(attributes: $attrs) { id tags }
        }
      """, %{"attrs" => %{
        "name" => "prod",
        "groupName" => "plrl:jit:prod",
        "duration" => "1h",
        "tags" => Jason.encode!(%{"tier" => "prod"})
      }}, %{current_user: admin_user()})

      assert cred["tags"] == %{"tier" => "prod"}
    end

    test "non admins cannot" do
      {:ok, %{errors: [_ | _]}} = run_query("""
        mutation Upsert($attrs: TemporaryCredentialAttributes!) {
          upsertTemporaryCredential(attributes: $attrs) { id }
        }
      """, %{"attrs" => %{"name" => "prod", "groupName" => "plrl:jit:prod", "duration" => "1h"}}, %{current_user: insert(:user)})
    end
  end

  describe "approveTemporaryCredentialRequest" do
    test "it needs sudo mode" do
      %{request: req, approver: approver} = setup_request()

      {:ok, %{errors: [%{message: msg}]}} = run_query("""
        mutation Approve($id: ID!) { approveTemporaryCredentialRequest(id: $id) { id status } }
      """, %{"id" => req.id}, %{current_user: approver})
      assert msg == Console.Middleware.SudoRequired.error()

      {:ok, %{data: %{"approveTemporaryCredentialRequest" => approved}}} = run_query("""
        mutation Approve($id: ID!) { approveTemporaryCredentialRequest(id: $id) { id status } }
      """, %{"id" => req.id}, %{current_user: approver, sudo: true})
      assert approved["status"] == "APPROVED"
    end
  end

  describe "fetchTemporaryCredential" do
    test "it needs sudo mode, and returns the jwt once" do
      %{request: req, requester: requester} = setup_request(:approved)
      query = """
        mutation Fetch($id: ID!) { fetchTemporaryCredential(id: $id) { token expiresAt request { status } } }
      """

      {:ok, %{errors: [_]}} = run_query(query, %{"id" => req.id}, %{current_user: requester})

      {:ok, %{data: %{"fetchTemporaryCredential" => res}}} = run_query(query, %{"id" => req.id}, %{current_user: requester, sudo: true})
      assert res["token"]
      assert res["request"]["status"] == "FULFILLED"

      {:ok, %{errors: [_]}} = run_query(query, %{"id" => req.id}, %{current_user: requester, sudo: true})
    end

    test "a credential can skip sudo mode, though approving never does" do
      %{request: req, requester: requester} = setup_request(:approved, sudo_required: false)

      {:ok, %{data: %{"fetchTemporaryCredential" => res}}} = run_query("""
        mutation Fetch($id: ID!) { fetchTemporaryCredential(id: $id) { token } }
      """, %{"id" => req.id}, %{current_user: requester})
      assert res["token"]

      %{request: req, approver: approver} = setup_request(:pending, sudo_required: false)
      {:ok, %{errors: [%{message: msg}]}} = run_query("""
        mutation Approve($id: ID!) { approveTemporaryCredentialRequest(id: $id) { id } }
      """, %{"id" => req.id}, %{current_user: approver})
      assert msg == Console.Middleware.SudoRequired.error()
    end
  end

  describe "scoped tokens" do
    test "they need the temporary_credential.write scope, and cluster.read" do
      %{cred: cred, cluster: cluster, requester: requester} = setup_request(:pending, sudo_required: false)
      create = """
        mutation Create($attrs: TemporaryCredentialRequestAttributes!) {
          createTemporaryCredentialRequest(attributes: $attrs) { id }
        }
      """
      vars = %{"attrs" => %{"credentialId" => cred.id, "clusterId" => cluster.id}}
      scoped = fn apis -> %{requester | scopes: Enum.map(apis, & %Console.Schema.AccessToken.Scope{api: &1})} end

      for apis <- [["catalog.write"], ["cluster.read"], ["temporary_credential.read", "cluster.read"], ["temporary_credential.write"]] do
        {:ok, %{errors: [_ | _]}} = run_query(create, vars, %{current_user: scoped.(apis)})
      end

      user = scoped.(["temporary_credential.write", "cluster.read"])
      {:ok, %{data: %{"createTemporaryCredentialRequest" => %{"id" => id}}}} = run_query(create, vars, %{current_user: user})

      Console.Repo.get!(Console.Schema.TemporaryCredentialRequest, id)
      |> Ecto.Changeset.change(%{status: :approved, approval_expires_at: Timex.now() |> Timex.shift(minutes: 30)})
      |> Console.Repo.update!()

      fetch = "mutation Fetch($id: ID!) { fetchTemporaryCredential(id: $id) { token } }"
      {:ok, %{errors: [_ | _]}} = run_query(fetch, %{"id" => id}, %{current_user: scoped.(["catalog.write"])})
      {:ok, %{data: %{"fetchTemporaryCredential" => %{"token" => token}}}} = run_query(fetch, %{"id" => id}, %{current_user: user})
      assert is_binary(token)
    end

    test "a read scope can look up a credential and a request" do
      %{cred: cred, request: req, requester: requester} = setup_request()
      user = %{requester | scopes: [%Console.Schema.AccessToken.Scope{api: "temporary_credential.read"}]}

      {:ok, %{data: %{"temporaryCredential" => %{"id" => id}}}} = run_query(
        "query Cred($name: String!) { temporaryCredential(name: $name) { id } }", %{"name" => cred.name}, %{current_user: user})
      assert id == cred.id

      {:ok, %{data: %{"temporaryCredentialRequest" => %{"status" => "PENDING"}}}} = run_query(
        "query Req($id: ID!) { temporaryCredentialRequest(id: $id) { status } }", %{"id" => req.id}, %{current_user: user})
    end
  end

  describe "temporaryCredentialRequest" do
    test "approvers and the requester can see a request by its external id, others can't" do
      %{request: req, requester: requester, approver: approver} = setup_request()
      query = """
        query Req($id: String!) { temporaryCredentialRequest(externalId: $id) { id canRespond cluster { id } } }
      """

      {:ok, %{data: %{"temporaryCredentialRequest" => found}}} = run_query(query, %{"id" => req.external_id}, %{current_user: approver})
      assert found["id"] == req.id
      assert found["canRespond"]
      # the approver can't read the cluster, so it isn't exposed to them
      refute found["cluster"]

      {:ok, %{data: %{"temporaryCredentialRequest" => found}}} = run_query(query, %{"id" => req.external_id}, %{current_user: requester})
      refute found["canRespond"]
      assert found["cluster"]["id"] == req.cluster_id

      {:ok, %{errors: [_]}} = run_query(query, %{"id" => req.external_id}, %{current_user: insert(:user)})
    end
  end

  describe "temporaryCredentials" do
    test "it lists the credentials you can request or approve" do
      %{cred: cred, requester: requester, cluster: cluster} = setup_request()
      insert(:temporary_credential)

      {:ok, %{data: %{"temporaryCredentials" => found}}} = run_query("""
        query Creds($cid: ID) { temporaryCredentials(first: 10, clusterId: $cid) { edges { node { id canRequest canApprove } } } }
      """, %{"cid" => cluster.id}, %{current_user: requester})

      assert [%{"node" => %{"id" => id, "canRequest" => true, "canApprove" => false}}] = found["edges"]
      assert id == cred.id
    end

    test "requestable credentials for a cluster match its project and tags, and only if you can read it" do
      project = insert(:project)
      user = insert(:user)
      cluster = insert(:cluster, project: project, read_bindings: [%{user_id: user.id}])
      insert(:tag, cluster: cluster, name: "tier", value: "prod")

      by_tags = insert(:temporary_credential, tags: %{"tier" => "prod"}, project: project)
      approve_only = insert(:temporary_credential, project: project)
      other_tags = insert(:temporary_credential, tags: %{"tier" => "dev"})
      insert(:policy_binding, policy_id: by_tags.request_policy_id, user: user)
      insert(:policy_binding, policy_id: approve_only.approve_policy_id, user: user)
      insert(:policy_binding, policy_id: other_tags.request_policy_id, user: user)

      query = """
        query Creds($cid: ID) {
          temporaryCredentials(first: 10, clusterId: $cid, requestable: true) {
            edges { node { id tags projectId } }
          }
        }
      """
      {:ok, %{data: %{"temporaryCredentials" => found}}} = run_query(query, %{"cid" => cluster.id}, %{current_user: user})

      assert [%{"node" => %{"id" => id, "tags" => %{"tier" => "prod"}, "projectId" => pid}}] = found["edges"]
      assert id == by_tags.id
      assert pid == project.id

      {:ok, %{data: %{"temporaryCredentials" => found}}} = run_query(query, %{"cid" => insert(:cluster, project: project).id}, %{current_user: user})
      assert found["edges"] == []
    end

    test "a credential's project is only shown to those who can read it" do
      project = insert(:project)
      user = insert(:user)
      cred = insert(:temporary_credential, project: project)
      insert(:policy_binding, policy_id: cred.request_policy_id, user: user)
      query = "query Cred($id: ID) { temporaryCredential(id: $id) { projectId project { id } } }"

      {:ok, %{data: %{"temporaryCredential" => found}}} = run_query(query, %{"id" => cred.id}, %{current_user: user})
      assert found["projectId"] == project.id
      assert found["project"] == nil

      {:ok, %{data: %{"temporaryCredential" => found}}} = run_query(query, %{"id" => cred.id}, %{current_user: admin_user()})
      assert found["project"]["id"] == project.id
    end
  end
  describe "temporaryCredentialRequests" do
    test "approvers see the requests they can approve, requesters their own" do
      %{request: req, requester: requester, approver: approver} = setup_request()
      insert(:temporary_credential_request)
      query = """
        query Reqs($approvable: Boolean) {
          temporaryCredentialRequests(first: 10, approvable: $approvable) { edges { node { id } } }
        }
      """

      {:ok, %{data: %{"temporaryCredentialRequests" => found}}} = run_query(query, %{"approvable" => true}, %{current_user: approver})
      assert ids_equal(Enum.map(found["edges"], & &1["node"]), [req])

      {:ok, %{data: %{"temporaryCredentialRequests" => found}}} = run_query(query, %{}, %{current_user: requester})
      assert ids_equal(Enum.map(found["edges"], & &1["node"]), [req])

      {:ok, %{data: %{"temporaryCredentialRequests" => found}}} = run_query(query, %{"approvable" => true}, %{current_user: requester})
      assert found["edges"] == []
    end
  end
end
