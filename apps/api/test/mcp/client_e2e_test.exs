defmodule Core.MCP.ClientE2ETest do
  @moduledoc """
  Drives the real listener started by `Api.Application` (Bandit on :3000) with the same Anubis
  client console uses to talk to MCP servers, over a real socket.
  """
  use Core.SchemaCase, async: false
  use Mimic
  alias Anubis.MCP.Response
  alias Core.MCP.Jwt

  @base_url "http://localhost:3000"

  setup :set_mimic_global

  # unique names per test, so a previous test's client can't still hold them
  setup do
    start_supervised!({Finch, name: __MODULE__.Finch})
    id = System.unique_integer([:positive])
    {:ok, names: %{client: :"mcp_e2e_client_#{id}", transport: :"mcp_e2e_transport_#{id}"}}
  end

  test "console's mcp client can list and call plural's tools", %{names: names} do
    stub(Jwt, :exchange, fn "token" -> {:ok, %{"groups" => ["sales"]}} end)
    user = insert(:user)
    {:ok, _} = start_client(names)
    client = names.client

    assert :ok = Anubis.Client.await_ready(client, timeout: 5_000)

    {:ok, %Response{result: %{"tools" => tools}}} = Anubis.Client.list_tools(client)
    assert length(tools) == 13
    assert Enum.find(tools, & &1["name"] == "account")["inputSchema"]["required"] == ["email"]

    {:ok, %Response{is_error: false, result: %{"content" => [%{"text" => text}]}}} =
      Anubis.Client.call_tool(client, "account", %{"email" => user.email})
    assert Jason.decode!(text)["id"] == user.id

    {:ok, %Response{is_error: true, result: %{"content" => [%{"text" => "email is required"}]}}} =
      Anubis.Client.call_tool(client, "account", %{})
  end

  test "unauthorized clients never get initialized", %{names: names} do
    test_pid = self()
    stub(Jwt, :exchange, fn "token" ->
      send(test_pid, :token_checked)
      {:ok, %{"groups" => ["eng"]}}
    end)

    {:ok, _} = start_client(names)

    # the request has to reach the router's auth check, and the client must never become ready
    assert_receive :token_checked, 5_000
    result =
      try do
        Anubis.Client.await_ready(names.client, timeout: 5_000)
      catch
        :exit, reason -> {:exit, reason}
      end

    refute result == :ok
  end

  # temporary, so a client that shuts down on a 403 isn't restarted by the test supervisor
  defp start_client(names) do
    start_supervised(%{
      id: names.client,
      start: {Anubis.Client, :start_link, [client_opts(names)]},
      type: :supervisor,
      restart: :temporary
    })
  end

  # mirrors Console.AI.MCP.ClientSupervisor's configuration
  defp client_opts(names) do
    [
      name: names.client,
      transport_name: names.transport,
      transport: {:streamable_http, [
        base_url: @base_url,
        headers: %{"authorization" => "Bearer token"},
        finch_name: __MODULE__.Finch
      ]},
      client_info: %{"name" => "Plural-test", "version" => "0.0.1"},
      protocol_version: "2025-06-18"
    ]
  end
end
