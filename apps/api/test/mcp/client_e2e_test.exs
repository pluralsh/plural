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

  setup do
    start_supervised!({Finch, name: __MODULE__.Finch})
    :ok
  end

  test "console's mcp client can list and call plural's tools" do
    stub(Jwt, :exchange, fn "token" -> {:ok, %{"groups" => ["sales"]}} end)
    user = insert(:user)
    client = start_client!()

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

  test "unauthorized clients never get initialized" do
    stub(Jwt, :exchange, fn "token" -> {:ok, %{"groups" => ["eng"]}} end)
    Process.flag(:trap_exit, true)

    # the client either reports the error or shuts down on the 403; it must never become ready
    result =
      with {:ok, _} <- Anubis.Client.start_link(client_opts()) do
        try do
          Anubis.Client.await_ready(__MODULE__.Client, timeout: 5_000)
        catch
          :exit, reason -> {:exit, reason}
        end
      end

    refute result == :ok
  end

  defp start_client!() do
    {:ok, _} = Anubis.Client.start_link(client_opts())
    __MODULE__.Client
  end

  # mirrors Console.AI.MCP.ClientSupervisor's configuration
  defp client_opts() do
    [
      name: __MODULE__.Client,
      transport_name: __MODULE__.Transport,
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
