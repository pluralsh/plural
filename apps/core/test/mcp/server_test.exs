defmodule Core.MCP.ServerTest do
  use Core.SchemaCase, async: true
  import ExUnit.CaptureLog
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

    test "raising tools return a safe isError result and log the exception" do
      log = capture_log(fn ->
        {:reply, resp, _} = Server.handle_tool_call("delete_user", %{"email" => "nobody@plural.sh"}, Frame.new())

        assert resp.isError
        assert [%{"text" => "no matching record found"}] = resp.content
      end)

      assert log =~ "MCP tool delete_user raised"
      assert log =~ "Ecto.NoResultsError"
    end

    # in prod the console repo exists, so a miss falls through Cloud.add_oidc_binding/2 as nil
    test "tools returning an unexpected value are isError results, not crashes" do
      insert(:repository, name: "console")
      user = insert(:user)
      inst = insert(:console_instance)

      log = capture_log(fn ->
        {:reply, resp, _} = Server.handle_tool_call(
          "add_oidc_binding",
          %{"instance_name" => inst.name, "email" => user.email},
          Frame.new()
        )

        assert resp.isError
        assert [%{"text" => "add_oidc_binding failed without a result"}] = resp.content
      end)

      assert log =~ "MCP tool add_oidc_binding returned an unexpected result: nil"
    end
  end
end
