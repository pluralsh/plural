defmodule Core.MCP.ServerTest do
  use Core.SchemaCase, async: true
  alias Anubis.Server.Frame
  alias Core.MCP.Server

  describe "server_tools/2" do
    test "it exposes every tool with its json schema" do
      tools = Server.server_tools([], Frame.new())

      assert length(tools) == 13
      account = Enum.find(tools, & &1.name == "account")
      assert account.input_schema.required == ["email"]
      assert account.validate_input.(%{"email" => "a"}) == {:ok, %{"email" => "a"}}
    end
  end

  describe "handle_tool_call/3" do
    test "it returns the tool result as text" do
      user = insert(:user)

      {:reply, resp, _} = Server.handle_tool_call("account", %{"email" => user.email}, Frame.new())

      refute resp.isError
      [%{"type" => "text", "text" => text}] = resp.content
      assert Jason.decode!(text)["id"] == user.id
    end

    test "tool errors are returned as isError results" do
      {:reply, resp, _} = Server.handle_tool_call("account", %{}, Frame.new())

      assert resp.isError
      assert [%{"text" => "email is required"}] = resp.content
    end

    test "unknown tools are protocol errors" do
      {:error, _, _} = Server.handle_tool_call("bogus", %{}, Frame.new())
    end
  end
end
