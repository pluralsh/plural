defmodule Core.Services.Cloud.OidcRotationTest do
  use Core.SchemaCase, async: false
  use Mimic
  alias Core.Schema.OIDCProvider
  alias Core.Clients.Hydra
  alias Core.Services.Cloud
  alias Core.Services.Cloud.OidcRotation

  setup do
    owner = insert(:user, service_account: true)
    repo = insert(:repository, name: "console")
    install = insert(:installation, user: owner, repository: repo)
    oidc = insert(:oidc_provider, installation: install, auth_method: :post, redirect_uris: ["https://console.example.com/oauth/callback"])
    binding = insert(:oidc_provider_binding, provider: oidc, user: owner)
    token = insert(:persisted_token, user: owner)
    %{configuration: conf} = Cloud.add_configuration(%{owner: owner}, "test", token.token, oidc, owner)
    {:ok, conf: conf, owner: owner, oidc: oidc, binding: binding}
  end

  defp ok_resp(svc_id),
    do: {:ok, %Req.Response{status: 200, body: %{"data" => %{"updateServiceDeployment" => %{"id" => svc_id}}}}}

  defp expect_new_client(cid \\ "new-client") do
    expect(Hydra, :create_client, fn %{redirect_uris: uris, token_endpoint_auth_method: "client_secret_post"} ->
      send self(), {:redirects, uris}
      {:ok, %Hydra.Client{client_id: cid, client_secret: "new-secret"}}
    end)
  end

  describe "#run/1" do
    test "it swaps the provider and configuration and syncs, keeping the old client resolvable", %{conf: conf, owner: owner, oidc: oidc, binding: binding} do
      %{external_id: svc_id} = inst = insert(:console_instance, type: :shared, owner: owner, configuration: conf)
      old = oidc.client_id

      expect_new_client()
      expect(Req, :post, fn _, [graphql: {_, %{id: ^svc_id, attributes: %{configuration: config}}}] ->
        send self(), {:config, config}
        ok_resp(svc_id)
      end)
      reject(&Hydra.delete_client/1)

      assert {:ok, %{stale: ^old}} = OidcRotation.rotate(inst)

      assert_receive {:redirects, ["https://console.example.com/oauth/callback"]}
      assert %{configuration: %{client_id: "new-client", client_secret: "new-secret"}} = refetch(inst)
      assert %OIDCProvider{client_id: "new-client", client_secret: "new-secret"} = provider = refetch(oidc)
      assert Core.Repo.preload(provider, [:bindings]).bindings |> Enum.map(& &1.id) == [binding.id]

      # the old client still resolves to the same access rules, so logins on old pods keep working
      retired = Core.Services.Repositories.get_oidc_provider_by_client!(old)
      assert retired.id != oidc.id
      assert Enum.map(retired.bindings, & &1.user_id) == [owner.id]
      assert OidcRotation.pending() == [{inst.name, old}]

      assert_receive {:config, config}
      assert Enum.find(config, & &1.name == :client_id).value == "new-client"
      assert Enum.find(config, & &1.name == :client_secret).value == "new-secret"
    end

    test "clear: true deletes the old client and its retired provider after the sync", %{conf: conf, owner: owner, oidc: oidc} do
      %{external_id: svc_id} = inst = insert(:console_instance, type: :shared, owner: owner, configuration: conf)
      old = oidc.client_id

      expect_new_client()
      expect(Req, :post, fn _, _ -> ok_resp(svc_id) end)
      expect(Hydra, :delete_client, fn ^old -> :ok end)

      assert {:ok, %{stale: nil}} = OidcRotation.rotate(inst, clear: true)
      refute Core.Repo.get_by(OIDCProvider, client_id: old)
      assert OidcRotation.pending() == []
    end

    test "clear/1 deletes the instance's retired clients and providers only", %{conf: conf, owner: owner, oidc: oidc} do
      %{external_id: svc_id} = inst = insert(:console_instance, type: :shared, owner: owner, configuration: conf)
      old = oidc.client_id
      # a live, installation-less provider held by the same service account must survive
      other = insert(:oidc_provider, owner: owner, installation: nil)
      expect_new_client()
      expect(Req, :post, fn _, _ -> ok_resp(svc_id) end)
      {:ok, _} = OidcRotation.rotate(inst)

      expect(Hydra, :delete_client, fn ^old -> :ok end)
      assert {:ok, [^old]} = OidcRotation.clear(refetch(inst))
      refute Core.Repo.get_by(OIDCProvider, client_id: old)
      assert refetch(other)
      assert refetch(oidc).client_id == "new-client"
      assert OidcRotation.pending() == []
    end

    test "clear/1 keeps the retired provider when hydra fails", %{conf: conf, owner: owner, oidc: oidc} do
      %{external_id: svc_id} = inst = insert(:console_instance, type: :shared, owner: owner, configuration: conf)
      expect_new_client()
      expect(Req, :post, fn _, _ -> ok_resp(svc_id) end)
      {:ok, _} = OidcRotation.rotate(inst)

      expect(Hydra, :delete_client, fn _ -> {:error, :unauthorized} end)
      assert {:error, _} = OidcRotation.clear(refetch(inst))
      assert Core.Repo.get_by(OIDCProvider, client_id: oidc.client_id)
    end

    test "a failed sync keeps the old client mapped and saves the new one", %{conf: conf, owner: owner, oidc: oidc} do
      old = oidc.client_id
      inst = insert(:console_instance, type: :shared, owner: owner, configuration: conf)
      expect_new_client()
      expect(Req, :post, fn _, _ -> {:error, :timeout} end)
      reject(&Hydra.delete_client/1)

      assert %{ok: [], error: [{_, _}]} = OidcRotation.run()

      assert refetch(inst).configuration.client_id == "new-client"
      assert refetch(oidc).client_id == "new-client"
      assert Core.Services.Repositories.get_oidc_provider_by_client!(old)
    end

    test "a failure to create the client changes nothing", %{conf: conf, owner: owner, oidc: oidc} do
      inst = insert(:console_instance, type: :shared, owner: owner, configuration: conf)
      expect(Hydra, :create_client, fn _ -> {:error, "boom"} end)
      reject(&Hydra.delete_client/1)

      assert %{error: [{_, "boom"}]} = OidcRotation.run()
      assert refetch(inst).configuration.client_id == oidc.client_id
      assert refetch(oidc).client_id == oidc.client_id
    end

    test "an instance without a provider is an error and creates nothing", %{conf: conf} do
      owner = insert(:user, service_account: true)
      insert(:console_instance, type: :shared, owner: owner, configuration: conf)
      reject(&Hydra.create_client/1)

      assert %{ok: [], error: [{_, "instance " <> _}]} = OidcRotation.run()
    end

    test "a sync that exits is turned into an error and the old client is kept", %{conf: conf, owner: owner} do
      inst = insert(:console_instance, type: :dedicated, owner: owner, configuration: conf)
      expect_new_client()
      expect(Core.Services.Cloud.Poller, :project, fn -> exit(:noproc) end)
      reject(&Hydra.delete_client/1)

      assert {:error, {:exit, :noproc}} = OidcRotation.rotate(inst)
      assert length(OidcRotation.pending()) == 1
    end

    test "dedicated instances keep the old client by default, which can be cleared afterwards", %{conf: conf, owner: owner, oidc: oidc} do
      %{external_id: stack_id} = inst = insert(:console_instance, type: :dedicated, owner: owner, configuration: conf)
      me_q = Core.Clients.Console.queries(:me_q)
      old = oidc.client_id

      expect_new_client()
      expect(Core.Services.Cloud.Poller, :repository, fn -> {:ok, "repo-id"} end)
      expect(Core.Services.Cloud.Poller, :project, fn -> {:ok, "proj-id"} end)
      expect(Req, :post, 2, fn
        _, [graphql: {^me_q, _}] -> {:ok, %Req.Response{status: 200, body: %{"data" => %{"me" => %{"id" => "me-id"}}}}}
        _, [graphql: {_, %{id: ^stack_id}}] ->
          {:ok, %Req.Response{status: 200, body: %{"data" => %{"updateStack" => %{"id" => stack_id}}}}}
      end)
      stub(Hydra, :delete_client, fn id -> flunk("unexpected hydra delete of #{id} before clear") end)

      assert {:ok, %{stale: ^old}} = OidcRotation.rotate(inst)

      expect(Hydra, :delete_client, fn ^old -> :ok end)
      assert {:ok, [^old]} = OidcRotation.clear(inst)
    end

    test "dry runs change nothing", %{conf: conf, owner: owner, oidc: oidc} do
      inst = insert(:console_instance, type: :shared, owner: owner, configuration: conf)
      reject(&Hydra.create_client/1)

      assert %{ok: [_]} = OidcRotation.run(dry_run: true)
      assert refetch(inst).configuration.client_id == oidc.client_id
    end
  end
end
