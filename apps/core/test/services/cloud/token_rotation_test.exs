defmodule Core.Services.Cloud.TokenRotationTest do
  use Core.SchemaCase, async: false
  use Mimic
  alias Core.Schema.PersistedToken
  alias Core.Services.Cloud
  alias Core.Services.Cloud.TokenRotation

  setup do
    oidc = insert(:oidc_provider)
    owner = insert(:user)
    old = insert(:persisted_token, user: owner)
    other = insert(:persisted_token, user: owner)
    %{configuration: conf} = Cloud.add_configuration(%{owner: owner}, "test", old.token, oidc, owner)
    {:ok, conf: conf, owner: owner, old: old, other: other}
  end

  defp ok_resp(svc_id),
    do: {:ok, %Req.Response{status: 200, body: %{"data" => %{"updateServiceDeployment" => %{"id" => svc_id}}}}}

  describe "#run/1" do
    test "it swaps the embedded token, syncs it and wipes the service account's old tokens", %{conf: conf, owner: owner, old: old} do
      %{external_id: svc_id} = inst = insert(:console_instance, type: :shared, owner: owner, configuration: conf)

      expect(Req, :post, fn _, [graphql: {_, %{id: ^svc_id, attributes: %{configuration: config}}}] ->
        send self(), {:config, config}
        ok_resp(svc_id)
      end)

      %{ok: [_], error: []} = TokenRotation.run()

      %{configuration: %{plural_token: token}} = refetch(inst)
      refute token == old.token
      hashed = Core.Schema.TokenHash.hash(token)
      assert [%PersistedToken{token: ^hashed} = rotated] = Core.Repo.all(PersistedToken.for_user(owner.id))
      assert PersistedToken.apis(rotated) == ["cluster.ping"]

      assert_receive {:config, config}
      assert Enum.find(config, & &1.name == :plural_token).value == token
    end

    test "a failed sync keeps both tokens valid and saves the new one", %{conf: conf, owner: owner, old: old, other: other} do
      inst = insert(:console_instance, type: :shared, owner: owner, configuration: conf)
      expect(Req, :post, fn _, _ -> {:error, :timeout} end)

      %{ok: [], error: [{_, _}]} = TokenRotation.run()

      %{configuration: %{plural_token: token}} = refetch(inst)
      refute token == old.token
      ids = Core.Repo.all(PersistedToken.for_user(owner.id)) |> Enum.map(& &1.id)
      assert length(ids) == 3
      assert Enum.all?([old.id, other.id], & &1 in ids)
      assert %PersistedToken{} = rotated = Core.Repo.one(PersistedToken.by_token(token))
      assert PersistedToken.apis(rotated) == ["cluster.ping"]
    end

    test "a sync that exits is turned into an error and nothing is deleted", %{conf: conf, owner: owner} do
      inst = insert(:console_instance, type: :dedicated, owner: owner, configuration: conf)
      expect(Core.Services.Cloud.Poller, :project, fn -> exit(:noproc) end)

      assert {:error, {:exit, :noproc}} = TokenRotation.rotate(inst)

      assert length(Core.Repo.all(PersistedToken.for_user(owner.id))) == 3
    end

    test "wipe/1 keeps the instance's saved token even when given a stale struct", %{conf: conf, owner: owner} do
      %{external_id: svc_id} = inst = insert(:console_instance, type: :shared, owner: owner, configuration: conf)
      expect(Req, :post, fn _, _ -> ok_resp(svc_id) end)

      {:ok, _} = TokenRotation.rotate(inst, wipe: false)
      saved = refetch(inst).configuration.plural_token

      assert {:ok, 2} = TokenRotation.wipe(inst) # `inst` still carries the old token
      hashed = Core.Schema.TokenHash.hash(saved)
      assert [%{token: ^hashed}] = Core.Repo.all(PersistedToken.for_user(owner.id))
    end

    test "dedicated instances aren't wiped by default, but can be afterwards", %{conf: conf, owner: owner, old: old} do
      %{external_id: stack_id} = inst = insert(:console_instance, type: :dedicated, owner: owner, configuration: conf)
      me_q = Core.Clients.Console.queries(:me_q)

      expect(Core.Services.Cloud.Poller, :repository, fn -> {:ok, "repo-id"} end)
      expect(Core.Services.Cloud.Poller, :project, fn -> {:ok, "proj-id"} end)
      expect(Req, :post, 2, fn
        _, [graphql: {^me_q, _}] -> {:ok, %Req.Response{status: 200, body: %{"data" => %{"me" => %{"id" => "me-id"}}}}}
        _, [graphql: {_, %{id: ^stack_id}}] ->
          {:ok, %Req.Response{status: 200, body: %{"data" => %{"updateStack" => %{"id" => stack_id}}}}}
      end)

      {:ok, _} = TokenRotation.rotate(inst)
      inst = refetch(inst)
      refute inst.configuration.plural_token == old.token
      assert length(Core.Repo.all(PersistedToken.for_user(owner.id))) == 3

      assert {:ok, 2} = TokenRotation.wipe(inst)
      assert [%{token: token}] = Core.Repo.all(PersistedToken.for_user(owner.id))
      assert token == Core.Schema.TokenHash.hash(inst.configuration.plural_token)
    end

    test "dry runs change nothing", %{conf: conf, owner: owner, old: old} do
      inst = insert(:console_instance, type: :shared, owner: owner, configuration: conf)
      %{ok: [_]} = TokenRotation.run(dry_run: true)
      assert refetch(inst).configuration.plural_token == old.token
    end
  end
end
