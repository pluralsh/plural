defmodule Console.AI.Workbench.MCP.ApprovalsTest do
  use Console.DataCase, async: false
  use Mimic
  alias Console.AI.Workbench.MCP
  alias Console.AI.Workbench.MCP.Approvals
  alias Console.Devboxes.{Control, Ingest, Threads}
  alias Console.Schema.{DevboxInstanceInteraction, WorkbenchMcpApproval}

  # approved calls run in console's own task supervisor
  setup :set_mimic_global

  describe "#approve/2 and #deny/2" do
    test "a workbench writer can approve" do
      writer = insert(:user)
      bench = insert(:workbench, write_bindings: [%{user_id: writer.id}])
      approval = approval(bench)

      {:ok, approved} = Approvals.approve(approval.id, writer)

      assert approved.status == :approved
      assert approved.approver_id == writer.id
      assert approved.decided_at
    end

    test "a workbench writer can deny" do
      writer = insert(:user)
      bench = insert(:workbench, write_bindings: [%{user_id: writer.id}])
      approval = approval(bench)

      {:ok, denied} = Approvals.deny(approval.id, writer)

      assert denied.status == :denied
      assert denied.approver_id == writer.id
    end

    test "readers can't decide" do
      reader = insert(:user)
      bench = insert(:workbench, read_bindings: [%{user_id: reader.id}])
      approval = approval(bench)

      {:error, _} = Approvals.approve(approval.id, reader)
      assert reload(approval).status == :pending
    end

    test "a decided approval can't be decided again" do
      approval = approval(insert(:workbench))
      {:ok, _} = Approvals.deny(approval.id, admin_user())

      {:error, msg} = Approvals.approve(approval.id, admin_user())
      assert msg =~ "already denied"
    end

    test "an approval past its deadline can't be approved" do
      approval = approval(insert(:workbench), expires_at: Timex.now() |> Timex.shift(seconds: -1))

      {:error, msg} = Approvals.approve(approval.id, admin_user())
      assert msg =~ "expired"
    end

    test "approvals for a devbox thread last days, others minutes" do
      thread = owned_thread()
      devbox = approval(thread.instance.workbench, session_id: thread.id, instance_id: thread.instance_id)
      plain = approval(insert(:workbench))

      assert Timex.diff(devbox.expires_at, Timex.now(), :hours) >= 71
      assert Timex.diff(plain.expires_at, Timex.now(), :minutes) <= 10
    end
  end

  describe "#await_outcome/3" do
    test "an approved call runs in console and its outcome comes back to the waiting call" do
      approval = approval(insert(:workbench))

      waiter = Task.async(fn -> Approvals.await_outcome(approval, :timer.seconds(10)) end)
      Process.sleep(100)
      {:ok, _} = Approvals.approve(approval.id, admin_user())

      # the requesting user can't write the workbench, so console won't run it, but the outcome still comes back
      {:error, msg} = Task.await(waiter)
      assert msg =~ "no longer available"

      approval = reload(approval)
      assert approval.executed_at
      assert approval.delivered_at
      assert approval.delivery == :inline
    end

    test "a denial comes back to the waiting call" do
      approval = approval(insert(:workbench))

      waiter = Task.async(fn -> Approvals.await_outcome(approval, :timer.seconds(10)) end)
      Process.sleep(100)
      {:ok, _} = Approvals.deny(approval.id, admin_user())

      {:error, msg} = Task.await(waiter)
      assert msg =~ "denied"
    end

    test "an approval without a thread expires when nobody decides while the call waits" do
      approval = approval(insert(:workbench))

      {:error, msg} = Approvals.await_outcome(approval, 50)

      assert msg =~ "not approved in time"
      assert reload(approval).status == :expired
    end

    test "a devbox call stops waiting, and the outcome goes to its thread as a prompt once decided" do
      thread = owned_thread()
      approval = approval(thread.instance.workbench, session_id: thread.id, instance_id: thread.instance_id, user: thread.user)

      {:pending, msg} = Approvals.await_outcome(approval, 50)
      assert msg =~ "waiting for the user's approval"
      assert reload(approval).status == :pending
      assert reload(approval).delivery == :async

      me = self()
      expect(Control.Test, :send_prompt, fn _, %{id: id}, [%{"type" => "text", "text" => text}], [], opts ->
        send(me, {:prompt, id, text, opts})
        :ok
      end)

      {:ok, _} = Approvals.deny(approval.id, admin_user())

      assert_receive {:prompt, id, text, opts}, 2_000
      assert id == thread.id
      assert text =~ "denied"
      # the box dedupes by prompt id, so a redelivery isn't taken twice
      assert opts[:prompt_id] == "mcp-approval:#{approval.id}"
      eventually(fn -> reload(approval).delivered_at end)
    end
  end

  describe "holding a devbox call" do
    setup do
      Application.put_env(:console, :mcp_approval_heartbeat, 40)
      on_exit(fn -> Application.delete_env(:console, :mcp_approval_heartbeat) end)
    end

    test "a held call reports progress while it waits, and gets the outcome as its own result" do
      thread = owned_thread()
      approval = approval(thread.instance.workbench, session_id: thread.id, instance_id: thread.instance_id, user: thread.user)
      me = self()
      reject(Control.Test, :send_prompt, 5)

      waiter = Task.async(fn ->
        Approvals.await_outcome(approval, 2_000, fn chunk, _ -> send(me, {:progress, chunk}) end)
      end)

      assert_receive {:progress, "Waiting on approval in Plural"}, 500
      assert_receive {:progress, "Waiting on approval in Plural"}, 500
      {:ok, _} = Approvals.deny(approval.id, admin_user())

      {:error, msg} = Task.await(waiter)
      assert msg =~ "denied"
      assert reload(approval).delivery == :inline
    end
  end

  describe "Edits.agent_window/1" do
    test "claude and codex calls are held under their own tool call limits, others briefly" do
      claude = insert(:devbox_instance_session, agent: :claude)
      codex = insert(:devbox_instance_session, agent: :codex)
      gemini = insert(:devbox_instance_session, agent: :gemini)

      assert Console.AI.Workbench.MCP.Edits.agent_window(claude.id) == :timer.minutes(14)
      assert Console.AI.Workbench.MCP.Edits.agent_window(codex.id) == :timer.seconds(270)
      assert Console.AI.Workbench.MCP.Edits.agent_window(gemini.id) == :timer.seconds(45)
    end
  end

  describe "background handoff" do
    test "an approval deleted before its outcome is handed to the thread is just skipped" do
      thread = owned_thread()
      approval = approval(thread.instance.workbench, session_id: thread.id, instance_id: thread.instance_id, user: thread.user)
      reject(Control.Test, :send_prompt, 5)

      log = ExUnit.CaptureLog.capture_log(fn ->
        {:ok, _} = Approvals.deny(approval.id, admin_user())
        # the handoff waits a moment for an inline call to take the outcome, so the approval can go first
        Console.Repo.delete!(reload(approval))
        Console.TestHelpers.drain_background_tasks(self())
      end)

      refute log =~ "terminating"
      refute log =~ "NoResultsError"
    end
  end

  describe "thread delivery" do
    test "a managed thread enqueues the edit-tool outcome once without approving the run's PR" do
      thread = owned_thread()
      run = insert_devbox_run( user: thread.user, runner_type: :devbox, devbox_instance: thread.instance,
                   devbox_instance_session: thread, approval: true)
      approval = approval(thread.instance.workbench, session_id: thread.id, instance_id: thread.instance_id, user: thread.user)
      reject(Control.Test, :send_prompt, 5)
      assert {:pending, _} = Approvals.await_outcome(approval, 50)
      assert {:ok, _} = Approvals.deny(approval.id, admin_user())
      eventually(fn -> reload(approval).delivered_at end)
      Approvals.sweep()
      assert [prompt] = Console.Schema.AgentPrompt.for_run(run.id) |> Console.Repo.all()
      assert prompt.prompt =~ "denied"
      refute refetch(run).approved_at
    end

    test "an expired approval isn't sent to its thread" do
      thread = owned_thread()
      approval = approval(thread.instance.workbench, session_id: thread.id, instance_id: thread.instance_id, user: thread.user)
      {:pending, msg} = Approvals.await_outcome(approval, 50)
      assert msg =~ "expires without running, and no message is sent"
      approval |> Ecto.Changeset.change(expires_at: Timex.now() |> Timex.shift(seconds: -1)) |> Console.Repo.update!()
      reject(Control.Test, :send_prompt, 5)

      Approvals.sweep()
      Process.sleep(300)
      Approvals.sweep()

      approval = reload(approval)
      assert approval.status == :expired
      refute approval.delivered_at
    end

    test "it stops at once when the thread is closed" do
      thread = owned_thread()
      approval = approval(thread.instance.workbench, session_id: thread.id, instance_id: thread.instance_id, user: thread.user)
      {:pending, _} = Approvals.await_outcome(approval, 50)
      thread |> Ecto.Changeset.change(status: :closed) |> Console.Repo.update!()
      reject(Control.Test, :send_prompt, 5)

      {:ok, _} = Approvals.deny(approval.id, admin_user())

      approval = eventually(fn -> reload(approval) |> then(& &1.delivery_error && &1) end)
      assert approval.delivery_error =~ "closed"
      assert approval.delivery_attempts == 30
      refute approval.delivered_at

      # the sweep doesn't pick it up again
      approval |> Ecto.Changeset.change(updated_at: Timex.now() |> Timex.shift(minutes: -10)) |> Console.Repo.update!()
      Approvals.sweep()
      assert reload(approval).delivery_attempts == 30
    end

    test "it stops when the instance has ended" do
      thread = owned_thread()
      approval = approval(thread.instance.workbench, session_id: thread.id, instance_id: thread.instance_id, user: thread.user)
      {:pending, _} = Approvals.await_outcome(approval, 50)
      thread.instance |> Ecto.Changeset.change(status: :completed) |> Console.Repo.update!()
      reject(Control.Test, :send_prompt, 5)

      {:ok, _} = Approvals.deny(approval.id, admin_user())

      approval = eventually(fn -> reload(approval) |> then(& &1.delivery_error && &1) end)
      assert approval.delivery_error =~ "ended"
      assert approval.delivery_attempts == 30
    end

    test "a failed delivery is retried by the sweep, a bounded number of times" do
      thread = owned_thread()
      approval = approval(thread.instance.workbench, session_id: thread.id, instance_id: thread.instance_id, user: thread.user)
      {:pending, _} = Approvals.await_outcome(approval, 50)
      stub(Control.Test, :send_prompt, fn _, _, _, _, _ -> {:error, "box unreachable"} end)

      {:ok, _} = Approvals.deny(approval.id, admin_user())
      approval = eventually(fn -> reload(approval) |> then(& &1.delivery_attempts == 1 && &1) end)
      assert approval.delivery_error =~ "unreachable"

      approval |> Ecto.Changeset.change(updated_at: Timex.now() |> Timex.shift(minutes: -10)) |> Console.Repo.update!()
      Approvals.sweep()
      assert reload(approval).delivery_attempts == 2

      approval |> Ecto.Changeset.change(delivery_attempts: 30, updated_at: Timex.now() |> Timex.shift(minutes: -10)) |> Console.Repo.update!()
      Approvals.sweep()
      assert reload(approval).delivery_attempts == 30
    end
  end

  describe "#elicitation_reply/4" do
    test "an accepted approve from the session that asked approves it as that user" do
      user = insert(:user)
      bench = insert(:workbench, write_bindings: [%{user_id: user.id}])
      approval = approval(bench, user: user, mcp_session_id: "sess-1")

      {:ok, decided} = Approvals.elicitation_reply(approval.id, reply("accept", %{"approve" => true}), user, "sess-1")

      assert decided.status == :approved
      assert decided.approver_id == user.id
    end

    test "declining, cancelling, or accepting without approve denies it" do
      user = insert(:user)
      bench = insert(:workbench, write_bindings: [%{user_id: user.id}])

      for r <- [reply("accept", %{"approve" => false}), reply("decline"), reply("cancel")] do
        approval = approval(bench, user: user, mcp_session_id: "sess-1")
        {:ok, decided} = Approvals.elicitation_reply(approval.id, r, user, "sess-1")
        assert decided.status == :denied
      end
    end

    test "replies from another session or user don't count" do
      user = insert(:user)
      bench = insert(:workbench, write_bindings: [%{user_id: user.id}])
      approval = approval(bench, user: user, mcp_session_id: "sess-1")

      {:error, _} = Approvals.elicitation_reply(approval.id, reply("accept", %{"approve" => true}), user, "sess-2")
      {:error, _} = Approvals.elicitation_reply(approval.id, reply("accept", %{"approve" => true}), admin_user(), "sess-1")
      assert reload(approval).status == :pending
    end

    test "devbox approvals can't be answered by elicitation" do
      thread = owned_thread(writer: true)
      approval = approval(thread.instance.workbench,
        session_id: thread.id, instance_id: thread.instance_id, user: thread.user, mcp_session_id: "sess-1")

      {:error, _} = Approvals.elicitation_reply(approval.id, reply("accept", %{"approve" => true}), thread.user, "sess-1")
      assert reload(approval).status == :pending
    end
  end

  describe "devbox thread interactions" do
    test "an approval is raised on its thread as console's own interaction, and answering it decides the approval" do
      thread = owned_thread(writer: true)
      approval = approval(thread.instance.workbench, session_id: thread.id, instance_id: thread.instance_id, user: thread.user)
      reject(Control.Test, :respond, 3)

      {:ok, interaction} = Threads.raise_mcp_approval(approval, "exec ls in default/foo")
      assert interaction.kind == :mcp_approval
      assert interaction.state == :pending
      assert interaction.session_id == thread.id
      assert interaction.mcp_approval_id == approval.id

      {:ok, answered} = Threads.respond(interaction.id, %{action: :accept, content: %{"approve" => true}}, thread.user)

      assert answered.state == :answered
      assert answered.answered_by_id == thread.user_id
      assert reload(approval).status == :approved
    end

    test "deciding on the approval page settles its interaction" do
      thread = owned_thread()
      approval = approval(thread.instance.workbench, session_id: thread.id, instance_id: thread.instance_id, user: thread.user)
      {:ok, interaction} = Threads.raise_mcp_approval(approval, "exec ls")

      {:ok, _} = Approvals.deny(approval.id, admin_user())

      settled = reload(interaction)
      assert settled.state == :answered
      assert settled.response["action"] == "decline"
    end

    test "a revert doesn't expire console's own interactions" do
      thread = owned_thread()
      approval = approval(thread.instance.workbench, session_id: thread.id, instance_id: thread.instance_id, user: thread.user)
      {:ok, interaction} = Threads.raise_mcp_approval(approval, "exec ls")
      daemon = insert(:devbox_instance_interaction, instance: thread.instance)

      {:ok, _} = Ingest.reset_index(thread.instance)

      assert reload(interaction).state == :pending
      assert reload(daemon).state == :expired
      assert interaction.external_id == DevboxInstanceInteraction.console_prefix() <> "mcp-approval:" <> approval.id
    end
  end

  describe "thread stage" do
    test "a thread with a pending approval needs review until it's decided" do
      thread = owned_thread()
      approval = approval(thread.instance.workbench, session_id: thread.id, instance_id: thread.instance_id, user: thread.user)

      {:ok, _} = Threads.raise_mcp_approval(approval, "exec ls")

      thread = Console.Repo.get!(Console.Schema.DevboxInstanceSession, thread.id)
      assert thread.mcp_approval_pending
      assert Console.Schema.DevboxInstanceSession.stage(thread) == :needs_review
      assert Console.Schema.DevboxInstanceSession.for_stages([:needs_review]) |> Console.Repo.all() |> Enum.map(& &1.id) == [thread.id]
      assert Console.Schema.DevboxInstanceSession.for_stages([:completed]) |> Console.Repo.all() == []

      {:ok, _} = Approvals.deny(approval.id, admin_user())

      thread = Console.Repo.get!(Console.Schema.DevboxInstanceSession, thread.id)
      refute thread.mcp_approval_pending
      assert Console.Schema.DevboxInstanceSession.stage(thread) == :completed
    end
  end

  describe "thread stage with concurrent approvals" do
    test "settling several approvals at once leaves the thread out of review" do
      thread = owned_thread()
      approvals = for _ <- 1..4 do
        approval = approval(thread.instance.workbench, session_id: thread.id, instance_id: thread.instance_id, user: thread.user)
        {:ok, _} = Threads.raise_mcp_approval(approval, "exec ls")
        approval
      end
      assert Console.Repo.get!(Console.Schema.DevboxInstanceSession, thread.id).mcp_approval_pending

      admin = admin_user()
      approvals
      |> Enum.map(fn a -> Task.async(fn -> Approvals.deny(a.id, admin) end) end)
      |> Enum.each(&({:ok, _} = Task.await(&1)))

      refute Console.Repo.get!(Console.Schema.DevboxInstanceSession, thread.id).mcp_approval_pending
    end
  end

  describe "Executor" do
    alias Console.AI.Workbench.MCP.Approvals.Executor

    test "a function replaced under the same name doesn't inherit the approval" do
      user = admin_user()
      bench = insert(:workbench)
      original = function_tool(bench, "deploy")
      {:ok, approval} = Approvals.create(%{
        tool: "http_function_call_deploy",
        arguments: %{"input" => %{"query" => "x"}, "explanation" => "ship it"},
        workbench_tool_id: original.id
      }, bench, user)

      Console.Repo.delete_all(Console.Schema.WorkbenchToolAssociation)
      Console.Repo.delete!(original)
      function_tool(bench, "deploy")
      reject(Req, :request, 1)

      {:ok, approval} = Executor.run(%{approval | status: :approved})
      assert approval.error =~ "replaced"
    end

    test "a function reconfigured after the approval was asked for doesn't run" do
      user = admin_user()
      bench = insert(:workbench)
      tool = function_tool(bench, "deploy")
      {:ok, approval} = Approvals.create(%{
        tool: "http_function_call_deploy",
        arguments: %{"input" => %{"query" => "x"}, "explanation" => "ship it"},
        workbench_tool_id: tool.id
      }, bench, user)

      tool |> Ecto.Changeset.change(updated_at: Timex.now() |> Timex.shift(minutes: 5)) |> Console.Repo.update!()
      reject(Req, :request, 1)

      {:ok, approval} = Executor.run(%{approval | status: :approved})
      assert approval.error =~ "changed"
    end

    test "the approved function runs" do
      user = admin_user()
      bench = insert(:workbench)
      tool = function_tool(bench, "deploy")
      {:ok, approval} = Approvals.create(%{
        tool: "http_function_call_deploy",
        arguments: %{"input" => %{"query" => "x"}, "explanation" => "ship it"},
        workbench_tool_id: tool.id
      }, bench, user)
      expect(Req, :request, fn _ -> {:ok, %Req.Response{status: 200, body: "shipped"}} end)

      {:ok, approval} = Executor.run(%{approval | status: :approved})
      assert approval.result =~ "shipped"
    end

    test "an approved MCP tool call runs, with the arguments that were approved" do
      {user, bench, tool, _} = mcp_bench()
      expect(MCP, :invoke, fn %{id: id}, "save", %{"title" => "x"} ->
        assert id == tool.id
        {:ok, "saved"}
      end)

      {:ok, approval} = mcp_approval(bench, user, tool)
      {:ok, approval} = Executor.run(%{approval | status: :approved})
      assert approval.result == "saved"
    end

    test "an MCP tool call doesn't run if its server was reconfigured or its tool replaced since" do
      {user, bench, tool, server} = mcp_bench()
      reject(&MCP.invoke/3)

      {:ok, approval} = mcp_approval(bench, user, insert(:workbench_tool))
      {:ok, approval} = Executor.run(%{approval | status: :approved})
      assert approval.error =~ "replaced"

      {:ok, approval} = mcp_approval(bench, user, tool)
      server |> Ecto.Changeset.change(updated_at: Timex.now() |> Timex.shift(minutes: 5)) |> Console.Repo.update!()
      {:ok, approval} = Executor.run(%{approval | status: :approved})
      assert approval.error =~ "changed"
    end
  end

  describe "#sweep/0" do
    test "it expires approvals past their deadline" do
      approval = approval(insert(:workbench), expires_at: Timex.now() |> Timex.shift(seconds: -1))

      Approvals.sweep()

      assert reload(approval).status == :expired
    end

    test "it records approved calls that never finished" do
      approval = approval(insert(:workbench))
      approval
      |> Ecto.Changeset.change(status: :approved, decided_at: Timex.now() |> Timex.shift(hours: -1))
      |> Console.Repo.update!()

      Approvals.sweep()

      approval = reload(approval)
      assert approval.error =~ "interrupted"
      assert approval.executed_at
    end
  end

  describe "#id_from_text/1" do
    test "it finds the approval linked from an elicitation" do
      approval = approval(insert(:workbench))
      {message, schema} = Approvals.elicitation(approval, "delete pod foo")

      assert Approvals.id_from_text(message) == approval.id
      assert message =~ "delete pod foo"
      assert schema["required"] == ["approve"]
    end

    test "it ignores other links" do
      refute Approvals.id_from_text("see https://example.com/workbenches/abc/jobs/#{Ecto.UUID.generate()}")
      refute Approvals.id_from_text(nil)
    end
  end

  defp approval(bench, attrs \\ []) do
    {user, attrs} = Keyword.pop_lazy(attrs, :user, fn -> insert(:user) end)
    {expires_at, attrs} = Keyword.pop(attrs, :expires_at)
    {:ok, approval} = Approvals.create(Map.merge(%{tool: "exec_k8s_pod", arguments: %{"command" => "ls"}}, Map.new(attrs)), bench, user)
    case expires_at do
      nil -> approval
      at -> approval |> Ecto.Changeset.change(expires_at: at) |> Console.Repo.update!()
    end
  end

  defp mcp_bench() do
    bench = insert(:workbench)
    server = insert(:mcp_server)
    tool = insert(:workbench_tool, tool: :mcp, name: "docs", mcp_server: server)
    insert(:workbench_tool_association, workbench: bench, tool: tool)
    stub(MCP, :list_tools, fn _ -> {:ok, [%Console.AI.MCP.Tool{name: "save", input_schema: %{}}]} end)
    {admin_user(), bench, tool, server}
  end

  defp mcp_approval(bench, user, tool),
    do: Approvals.create(%{tool: "mcp_docs_save", arguments: %{"title" => "x"}, workbench_tool_id: tool.id}, bench, user)

  defp function_tool(bench, name) do
    tool = insert(:workbench_tool,
      tool: :http,
      name: name,
      configuration: %Console.Schema.WorkbenchTool.Configuration{
        http: %Console.Schema.WorkbenchTool.Configuration.HttpConfiguration{
          url: "https://example.com/deploy",
          method: :post,
          function: true,
          body: ~s({"q": "{{ input.query }}"}),
          input_schema: %{"type" => "object", "properties" => %{"query" => %{"type" => "string"}}, "required" => ["query"]}
        }
      }
    )
    insert(:workbench_tool_association, workbench: bench, tool: tool)
    tool
  end

  defp reply(action, content \\ nil) do
    result = if content, do: %{"action" => action, "content" => content}, else: %{"action" => action}
    %{"jsonrpc" => "2.0", "id" => "x", "result" => result}
  end

  defp owned_thread(attrs \\ []) do
    user = insert(:user)
    wb_attrs = [read_bindings: [%{user_id: user.id}]]
    wb_attrs = if attrs[:writer], do: Keyword.put(wb_attrs, :write_bindings, [%{user_id: user.id}]), else: wb_attrs
    inst = insert(:devbox_instance, user: user, workbench: insert(:workbench, wb_attrs), devbox: insert(:devbox))
    insert(:devbox_instance_session, instance: inst, user: user)
    |> Console.Repo.preload([:user, instance: :workbench])
  end

  defp eventually(fun, tries \\ 40) do
    case fun.() do
      v when v in [nil, false] and tries > 0 ->
        Process.sleep(50)
        eventually(fun, tries - 1)
      v when v in [nil, false] -> flunk("condition never held")
      v -> v
    end
  end

  defp reload(%WorkbenchMcpApproval{id: id}), do: Console.Repo.get!(WorkbenchMcpApproval, id)
  defp reload(%DevboxInstanceInteraction{id: id}), do: Console.Repo.get!(DevboxInstanceInteraction, id)
end
