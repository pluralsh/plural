defmodule Console.Devboxes.IngestTest do
  use Console.DataCase, async: true
  use Mimic
  alias Console.Devboxes.Ingest
  alias Console.Schema.{DevboxInstanceSession, DevboxInstanceInteraction, DevboxInstance, PullRequest, Workbench}
  alias Console.PubSub

  describe "#register_gateway/2" do
    test "it returns the live instances of the cluster with their leases" do
      inst = insert(:devbox_instance, viewer_lease_until: Timex.now() |> Timex.shift(minutes: 1))
      insert(:devbox_instance, devbox: inst.devbox, status: :cancelled)
      insert(:devbox_instance)

      {:ok, %{cluster_id: cid, instances: [summary]}} = Ingest.register_gateway(%{}, inst.devbox.cluster)

      assert cid == inst.devbox.cluster_id
      assert summary.instance_id == inst.id
      assert [%{kind: :viewer}] = summary.leases
    end
  end

  describe "#heartbeat/2" do
    test "it updates idle state and returns unknown or ended instances" do
      inst = insert(:devbox_instance)
      ended = insert(:devbox_instance, devbox: inst.devbox, status: :completed)
      unknown = Ecto.UUID.generate()

      {:ok, %{unknown_instance_ids: ids}} = Ingest.heartbeat(%{instances: [
        %{instance_id: inst.id, idle: %{idle: true, message: "no activity"}},
        %{instance_id: ended.id},
        %{instance_id: unknown}
      ]}, inst.devbox.cluster)

      assert Enum.sort(ids) == Enum.sort([ended.id, unknown])
      assert refetch(inst).idle_state.idle
    end

    test "a heartbeat replaces the previous idle state" do
      inst = insert(:devbox_instance, idle_state: %{idle: true, suspends_at: Timex.now(), message: "idle"})

      Ingest.heartbeat(%{instances: [%{instance_id: inst.id, idle: %{idle: false, message: "agent working"}}]}, inst.devbox.cluster)

      assert %{idle: false, suspends_at: nil, message: "agent working"} = refetch(inst).idle_state
    end

    test "idleness held over from an earlier run is ignored" do
      woke = Timex.now() |> Timex.shift(seconds: -5)
      inst = insert(:devbox_instance, status: :running, awake_since: woke)
      suspended = insert(:devbox_instance, devbox: inst.devbox, status: :suspended)
      held_over = %{idle: true, idle_since: Timex.shift(woke, minutes: -6), suspend_at: Timex.shift(woke, seconds: -20)}

      Ingest.heartbeat(%{instances: [
        %{instance_id: inst.id, idle: held_over},
        %{instance_id: suspended.id, idle: held_over}
      ]}, inst.devbox.cluster)

      refute refetch(inst).idle_state
      refute refetch(suspended).idle_state

      Ingest.heartbeat(%{instances: [%{instance_id: inst.id, idle: %{held_over | suspend_at: Timex.shift(woke, minutes: 5)}}]}, inst.devbox.cluster)
      assert refetch(inst).idle_state.idle
    end

    test "busy reasons keep their kind" do
      inst = insert(:devbox_instance)

      Ingest.heartbeat(%{instances: [%{instance_id: inst.id, idle: %{idle: false, busy_reasons: [
        %{kind: :BUSY_REASON_KIND_AGENT_TURN, detail: "6bb88f0c", thread_id: "6bb88f0c"},
        %{kind: "BUSY_REASON_KIND_TOTALLY_NEW_KIND_#{System.unique_integer([:positive])}", detail: "x"}
      ]}}]}, inst.devbox.cluster)

      assert [%{"kind" => "agent_turn", "thread_id" => "6bb88f0c"}, %{"kind" => "totally_new_kind_" <> _}] =
               refetch(inst).idle_state.busy_reasons
    end

    test "it broadcasts changed busy reasons, but not a moved deadline" do
      inst = insert(:devbox_instance, status: :running)
      cluster = inst.devbox.cluster
      job = fn id, until -> %{kind: :BUSY_REASON_KIND_TERMINAL_JOB, thread_id: "t1", terminal_id: id, until: until} end
      now = Timex.now()

      Ingest.heartbeat(%{instances: [%{instance_id: inst.id, idle: %{idle: false, busy_reasons: [job.("bg-1", now)]}}]}, cluster)
      assert_receive {:event, %PubSub.DevboxInstanceUpdated{item: %DevboxInstance{idle_state: %{busy_reasons: [_]}}}}

      Ingest.heartbeat(%{instances: [%{instance_id: inst.id, idle: %{idle: false, busy_reasons: [job.("bg-1", Timex.shift(now, minutes: 1))]}}]}, cluster)
      refute_receive {:event, %PubSub.DevboxInstanceUpdated{}}

      Ingest.heartbeat(%{instances: [%{instance_id: inst.id, idle: %{idle: false, busy_reasons: []}}]}, cluster)
      assert_receive {:event, %PubSub.DevboxInstanceUpdated{item: %DevboxInstance{idle_state: %{busy_reasons: []}}}}
    end

    test "a heartbeat carrying an idle state older than the stored one doesn't take it back" do
      inst = insert(:devbox_instance, status: :running, status_generation: 1)
      cluster = inst.devbox.cluster
      now = Timex.now()
      hydrating = %{kind: :BUSY_REASON_KIND_TERMINAL_JOB, terminal_id: "workspace-hydration", detail: "Preparing worktrees 23/25"}

      {:ok, _} = Ingest.report_instance_status(%{instance_id: inst.id, status: :INSTANCE_STATUS_RUNNING, generation: 2,
        idle: %{idle: false, busy_reasons: [], evaluated_at: now}}, cluster)
      assert_receive {:event, %PubSub.DevboxInstanceUpdated{}}

      Ingest.heartbeat(%{instances: [%{instance_id: inst.id,
        idle: %{idle: false, busy_reasons: [hydrating], evaluated_at: Timex.shift(now, seconds: -1)}}]}, cluster)
      assert refetch(inst).idle_state.busy_reasons == []
      refute_receive {:event, %PubSub.DevboxInstanceUpdated{}}

      Ingest.heartbeat(%{instances: [%{instance_id: inst.id,
        idle: %{idle: true, busy_reasons: [], evaluated_at: Timex.shift(now, seconds: 1)}}]}, cluster)
      assert refetch(inst).idle_state.idle
      assert_receive {:event, %PubSub.DevboxInstanceUpdated{}}
    end
  end

  describe "late answers" do
    test "a replayed expiry doesn't undo a late answer" do
      inst = insert(:devbox_instance, status: :running)
      interaction = insert(:devbox_instance_interaction, instance: inst, state: :answered, revision: 0, external_id: "int-late")

      {:ok, _} = Ingest.upsert_instance_index(%{instance_id: inst.id, offset: 1,
        interactions: [%{interaction_id: "int-late", state: :INTERACTION_STATE_EXPIRED, revision: 3}]}, inst.devbox.cluster)

      assert refetch(interaction).state == :answered
    end
  end

  describe "#report_instance_status/2" do
    test "it applies valid transitions and notifies" do
      inst = insert(:devbox_instance, status: :pending)

      {:ok, updated} = Ingest.report_instance_status(%{
        instance_id: inst.id,
        status: :INSTANCE_STATUS_RUNNING,
        generation: 1,
        actor_id: "actor-1"
      }, inst.devbox.cluster)

      assert updated.status == :running
      assert updated.status_generation == 1
      assert updated.actor_ref == "actor-1"
      assert updated.started_at
      assert_receive {:event, %PubSub.DevboxInstanceUpdated{}}
    end

    test "a report that changes no status still broadcasts the idle state it records" do
      inst = insert(:devbox_instance, status: :snapshotting, status_generation: 1)

      {:ok, _} = Ingest.report_instance_status(%{instance_id: inst.id, generation: 2,
        idle: %{idle: false, busy_reasons: [%{kind: :BUSY_REASON_KIND_TERMINAL_JOB, terminal_id: "bg-1"}]}}, inst.devbox.cluster)

      assert_receive {:event, %PubSub.DevboxInstanceUpdated{item: %DevboxInstance{idle_state: %{busy_reasons: [%{"terminal_id" => "bg-1"}]}}}}
    end

    test "a running report broadcasts the busy reasons it carries" do
      inst = insert(:devbox_instance, status: :running, status_generation: 1)

      {:ok, _} = Ingest.report_instance_status(%{instance_id: inst.id, status: :INSTANCE_STATUS_RUNNING,
        idle: %{idle: false, busy_reasons: [%{kind: :BUSY_REASON_KIND_TERMINAL_JOB, thread_id: "t1", terminal_id: "bg-1", tool_call_id: "tc-bg"}]}}, inst.devbox.cluster)

      assert_receive {:event, %PubSub.DevboxInstanceUpdated{item: %DevboxInstance{idle_state: %{busy_reasons: [%{"terminal_id" => "bg-1", "tool_call_id" => "tc-bg"}]}}}}
    end

    test "a suspend explains its reason, including ones console has no atom for" do
      inst = insert(:devbox_instance, status: :running)

      {:ok, updated} = Ingest.report_instance_status(%{
        instance_id: inst.id,
        status: :INSTANCE_STATUS_SUSPENDED,
        suspend_reason: :SUSPEND_REASON_HOME_UNAVAILABLE,
        generation: 1
      }, inst.devbox.cluster)

      assert updated.status == :suspended
      assert updated.status_reason == "suspended: home unavailable"
    end

    test "a wake the gateway reports as resuming, then failing, ends suspended with why" do
      inst = insert(:devbox_instance, status: :suspended, status_reason: "suspended: idle", status_generation: 1)

      {:ok, resuming} = Ingest.report_instance_status(%{instance_id: inst.id, status: :INSTANCE_STATUS_PROVISIONING,
        message: "resuming", generation: 2}, inst.devbox.cluster)
      assert resuming.status == :provisioning
      assert resuming.status_reason == "resuming"

      {:ok, failed} = Ingest.report_instance_status(%{instance_id: inst.id, status: :INSTANCE_STATUS_SUSPENDED,
        suspend_reason: :SUSPEND_REASON_IDLE, message: "resume failed: no worker has room", generation: 3}, inst.devbox.cluster)
      assert failed.status == :suspended
      assert failed.status_reason == "resume failed: no worker has room"
    end

    test "resuming clears the idle state from before the suspend" do
      past = Timex.now() |> Timex.shift(minutes: -5)
      inst = insert(:devbox_instance, status: :suspended, idle_state: %{idle: true, idle_since: past, suspends_at: past})

      {:ok, updated} = Ingest.report_instance_status(%{instance_id: inst.id, status: :INSTANCE_STATUS_RUNNING, generation: 1}, inst.devbox.cluster)

      assert updated.status == :running
      assert %{idle: false, idle_since: nil, suspends_at: nil} = updated.idle_state
    end

    test "a resume carrying the suspended run's idleness still clears it" do
      past = Timex.now() |> Timex.shift(seconds: -20)
      inst = insert(:devbox_instance, status: :suspended)

      {:ok, updated} = Ingest.report_instance_status(%{
        instance_id: inst.id,
        status: :INSTANCE_STATUS_RUNNING,
        generation: 1,
        idle: %{idle: true, idle_since: past, suspend_at: past}
      }, inst.devbox.cluster)

      assert updated.status == :running
      assert %{idle: false, suspends_at: nil} = updated.idle_state
    end

    test "it records the daemon version and the outcome of an update to another revision" do
      inst = insert(:devbox_instance, status: :suspended, template_revision: "2")
      cluster = inst.devbox.cluster

      {:ok, moving} = Ingest.report_instance_status(%{
        instance_id: inst.id,
        status: :INSTANCE_STATUS_SUSPENDED,
        generation: 1,
        template_revision: 2,
        rebase_state: :REBASE_STATE_IN_PROGRESS,
        rebase_revision: 3
      }, cluster)
      assert moving.rebase_state == :in_progress
      assert moving.rebase_revision == "3"

      {:ok, updated} = Ingest.report_instance_status(%{
        instance_id: inst.id,
        status: :INSTANCE_STATUS_RUNNING,
        generation: 2,
        template_revision: 3,
        daemon_version: "0.12.1",
        rebase_state: :REBASE_STATE_SUCCEEDED,
        rebase_revision: 3
      }, cluster)
      assert updated.template_revision == "3"
      assert updated.daemon_version == "0.12.1"
      assert updated.rebase_state == :succeeded
      assert updated.last_rebased_at
      refute updated.rebase_error

      # the gateway repeats the outcome with every report, which isn't another update
      {:ok, again} = Ingest.report_instance_status(%{
        instance_id: inst.id,
        status: :INSTANCE_STATUS_SUSPENDED,
        generation: 3,
        template_revision: 3,
        rebase_state: :REBASE_STATE_SUCCEEDED,
        rebase_revision: 3
      }, cluster)
      assert DateTime.compare(again.last_rebased_at, updated.last_rebased_at) == :eq

      # and a report without one leaves it alone
      {:ok, same} = Ingest.report_instance_status(%{instance_id: inst.id, status: :INSTANCE_STATUS_RUNNING, generation: 4}, cluster)
      assert same.rebase_state == :succeeded
      assert same.daemon_version == "0.12.1"
    end

    test "the deadline of a forced update follows the gateway's reports" do
      inst = insert(:devbox_instance, status: :running, template_revision: "2")
      cluster = inst.devbox.cluster
      deadline = DateTime.add(DateTime.utc_now(), 600) |> DateTime.truncate(:second)

      {:ok, warned} = Ingest.report_instance_status(%{
        instance_id: inst.id,
        status: :INSTANCE_STATUS_RUNNING,
        generation: 1,
        update_deadline: %{seconds: DateTime.to_unix(deadline), nanos: 0}
      }, cluster)
      assert DateTime.compare(warned.update_deadline_at, deadline) == :eq

      # every report of the gateway's record carries it, so one without clears it
      {:ok, cleared} = Ingest.report_instance_status(%{instance_id: inst.id, status: :INSTANCE_STATUS_RUNNING, generation: 2}, cluster)
      refute cleared.update_deadline_at
    end

    test "a failed update keeps its reason and the revision the instance went back to" do
      inst = insert(:devbox_instance, status: :suspended, template_revision: "2", rebase_state: :in_progress)

      {:ok, failed} = Ingest.report_instance_status(%{
        instance_id: inst.id,
        status: :INSTANCE_STATUS_RUNNING,
        generation: 1,
        template_revision: 2,
        rebase_state: :REBASE_STATE_FAILED,
        rebase_message: "actor crashed: exit code 1",
        rebase_revision: 3
      }, inst.devbox.cluster)

      assert failed.template_revision == "2"
      assert failed.rebase_state == :failed
      assert failed.rebase_error == "actor crashed: exit code 1"
      assert failed.rebase_revision == "3"
      refute failed.last_rebased_at
    end

    test "it ignores stale generations" do
      inst = insert(:devbox_instance, status: :running, status_generation: 5)

      {:ok, same} = Ingest.report_instance_status(%{instance_id: inst.id, status: :suspended, generation: 4}, inst.devbox.cluster)

      assert same.status == :running
    end

    test "ended instances stay ended" do
      inst = insert(:devbox_instance, status: :cancelled)

      {:ok, %{status: :cancelled}} = Ingest.report_instance_status(%{instance_id: inst.id, status: :running, generation: 1}, inst.devbox.cluster)
    end

    test "terminal reports revoke credentials" do
      inst = insert(:devbox_instance, status: :running)

      {:ok, failed} = Ingest.report_instance_status(%{instance_id: inst.id, status: :failed, error: %{message: "oom"}}, inst.devbox.cluster)

      assert failed.status == :failed
      assert failed.status_reason == "oom"
      assert failed.credentials_revoked_at
    end

    test "a crash is recorded, and later reports leave it" do
      inst = insert(:devbox_instance, status: :running)

      {:ok, crashed} = Ingest.report_instance_status(%{
        instance_id: inst.id,
        status: :INSTANCE_STATUS_SUSPENDED,
        suspend_reason: :SUSPEND_REASON_DAEMON_UNRESPONSIVE,
        message: "the box crashed and was restored to its last suspend",
        crash: "killed for exceeding its memory limit",
        generation: 1
      }, inst.devbox.cluster)

      assert crashed.crash_reason == "killed for exceeding its memory limit"
      assert crashed.crashed_at

      {:ok, resumed} = Ingest.report_instance_status(%{instance_id: inst.id, status: :INSTANCE_STATUS_RUNNING, generation: 2}, inst.devbox.cluster)

      assert resumed.status == :running
      assert resumed.crash_reason == "killed for exceeding its memory limit"
      assert resumed.crashed_at == crashed.crashed_at
    end

    test "clusters can't report on other clusters' instances" do
      inst = insert(:devbox_instance)

      {:error, _} = Ingest.report_instance_status(%{instance_id: inst.id, status: :failed}, insert(:cluster))
    end

    test "an index reset unsticks threads and lets the reverted box's lower revisions apply" do
      inst = insert(:devbox_instance, status: :running, foreground_state: :running, running_threads: 1, waiting_threads: 1, index_revision: 40)
      running = insert(:devbox_instance_session,
        instance: inst,
        acp_session_id: "s1",
        foreground_state: :running,
        revision: 30,
        queued_prompts: [%Console.Schema.DevboxInstanceSession.QueuedPrompt{prompt_id: "p1", text: "next"}]
      )
      waiting = insert(:devbox_instance_session, instance: inst, acp_session_id: "s2", status: :waiting, foreground_state: :requires_action, revision: 12)
      idle = insert(:devbox_instance_session, instance: inst, acp_session_id: "s3", revision: 9, title: "untouched")
      background = insert(:devbox_instance_session, instance: inst, acp_session_id: "s4", revision: 5, background_work: %{"bg-1" => %{"command" => "npm run dev"}})
      pending = insert(:devbox_instance_interaction, instance: inst, external_id: "int-1", state: :pending, revision: 4)

      {:ok, updated} = Ingest.report_instance_status(%{
        instance_id: inst.id,
        status: :INSTANCE_STATUS_SUSPENDED,
        suspend_reason: :SUSPEND_REASON_DAEMON_UNRESPONSIVE,
        message: "the box crashed and was restored to its last suspend",
        generation: 1,
        index_reset: true
      }, inst.devbox.cluster)

      assert updated.status == :suspended
      assert updated.foreground_state == :idle
      assert updated.running_threads == 0
      assert updated.waiting_threads == 0
      assert updated.index_revision == 0

      running = refetch(running)
      assert running.foreground_state == :idle
      assert running.queued_prompts == []
      assert running.revision == 0

      waiting = refetch(waiting)
      assert waiting.status == :active
      assert waiting.foreground_state == :idle

      assert refetch(idle).revision == 0
      assert refetch(idle).title == "untouched"
      assert DevboxInstanceSession.stage(refetch(background)) == :completed
      assert refetch(pending).state == :expired
      assert refetch(pending).revision == 0
      # every unstuck thread is published, in no particular order
      published = for _ <- 1..3, do: (assert_receive {:event, %PubSub.DevboxThreadUpdated{item: %{id: id}}}; id)
      assert Enum.sort(published) == Enum.sort([running.id, waiting.id, background.id])

      {:ok, %{sessions_applied: 1}} = Ingest.upsert_instance_index(%{
        instance_id: inst.id,
        sessions: [%{thread_id: running.id, session_id: "s1", revision: 3, foreground: %{state: :FOREGROUND_STATE_KIND_RUNNING}}],
        aggregate: %{revision: 2, foreground: :FOREGROUND_STATE_KIND_RUNNING, running_threads: 1}
      }, inst.devbox.cluster)

      assert refetch(running).foreground_state == :running
      assert refetch(inst).running_threads == 1
    end

    test "a stale report doesn't reset the index" do
      inst = insert(:devbox_instance, status: :running, status_generation: 5, index_revision: 40)
      thread = insert(:devbox_instance_session, instance: inst, foreground_state: :running, revision: 30)

      {:ok, _} = Ingest.report_instance_status(%{instance_id: inst.id, status: :suspended, generation: 4, index_reset: true}, inst.devbox.cluster)

      assert refetch(thread).foreground_state == :running
      assert refetch(inst).index_revision == 40
    end
  end

  describe "#report_snapshot/2" do
    test "it marks a snapshot ready" do
      snapshot = insert(:devbox_snapshot, status: :pending, tag_ref: nil)

      {:ok, ready} = Ingest.report_snapshot(%{
        snapshot_id: snapshot.id,
        state: :SNAPSHOT_STATE_SUCCEEDED,
        snapshot: %{tag: "registry/x@sha256:1", repository_scope: "https://git.example/group/app", fidelity: :SNAPSHOT_FIDELITY_MEMORY},
        size_bytes: 1024
      }, snapshot.devbox.cluster)

      assert ready.status == :ready
      assert ready.tag_ref == "registry/x@sha256:1"
      assert ready.repository_scope == "https://git.example/group/app"
      assert ready.fidelity == :memory
      assert ready.size_bytes == 1024
    end

    test "it saves the tag and revision of a snapshot as the gateway reports them" do
      snapshot = insert(:devbox_snapshot, status: :pending, tag_ref: nil, template_revision: "3")

      {:ok, ready} = Ingest.report_snapshot(reported_snapshot(snapshot, 2), snapshot.devbox.cluster)

      assert ready.status == :ready
      assert ready.tag_ref == "registry/x@sha256:1"
      assert ready.fidelity == :filesystem
      # a suspended instance moved to revision 3 that hasn't started on it yet is still on revision 2
      assert ready.template_revision == "2"
    end

    test "it keeps the instance's revision when the gateway reports none" do
      snapshot = insert(:devbox_snapshot, status: :pending, template_revision: "3")

      {:ok, ready} = Ingest.report_snapshot(reported_snapshot(snapshot, 0), snapshot.devbox.cluster)

      assert ready.status == :ready
      assert ready.template_revision == "3"
    end

    test "it marks a snapshot failed" do
      snapshot = insert(:devbox_snapshot, status: :pending)

      {:ok, failed} = Ingest.report_snapshot(%{snapshot_id: snapshot.id, state: :failed, error: %{message: "push failed"}}, snapshot.devbox.cluster)

      assert failed.status == :failed
      assert failed.error == "push failed"
    end
  end

  describe "#upsert_instance_index/2" do
    test "a later turn without an error clears the last one" do
      inst = insert(:devbox_instance)
      thread = insert(:devbox_instance_session,
        instance: inst,
        acp_session_id: "s1",
        stop_reason: "error",
        error: %{"message" => "API Error: 400"}
      )

      {:ok, _} = Ingest.upsert_instance_index(%{
        instance_id: inst.id,
        sessions: [%{thread_id: thread.id, session_id: "s1", revision: 2, foreground: %{state: :FOREGROUND_STATE_KIND_RUNNING}}]
      }, inst.devbox.cluster)

      updated = refetch(thread)
      assert updated.foreground_state == :running
      refute updated.error
      refute updated.stop_reason

      {:ok, _} = Ingest.upsert_instance_index(%{
        instance_id: inst.id,
        sessions: [%{thread_id: thread.id, session_id: "s1", revision: 3, title: "renamed"}]
      }, inst.devbox.cluster)

      assert refetch(thread).title == "renamed"
    end

    test "background work keeps a finished turn's thread running until it ends" do
      inst = insert(:devbox_instance)
      thread = insert(:devbox_instance_session, instance: inst, acp_session_id: "s1")
      work = [%{"id" => "bg-1", "label" => "mix compile"}]

      {:ok, _} = Ingest.upsert_instance_index(%{
        instance_id: inst.id,
        sessions: [%{thread_id: thread.id, session_id: "s1", revision: 2,
                     foreground: %{state: :FOREGROUND_STATE_KIND_IDLE, stop_reason: "end_turn", background_work: work}}]
      }, inst.devbox.cluster)

      updated = refetch(thread)
      assert %{"value" => [%{"id" => "bg-1"}]} = updated.background_work
      assert DevboxInstanceSession.stage(updated) == :running

      {:ok, _} = Ingest.upsert_instance_index(%{
        instance_id: inst.id,
        sessions: [%{thread_id: thread.id, session_id: "s1", revision: 3,
                     foreground: %{state: :FOREGROUND_STATE_KIND_IDLE, stop_reason: "end_turn"}}]
      }, inst.devbox.cluster)

      updated = refetch(thread)
      refute updated.background_work
      assert DevboxInstanceSession.stage(updated) == :completed
    end

    test "it upserts sessions and interactions and links subagents" do
      inst = insert(:devbox_instance)
      thread = insert(:devbox_instance_session, instance: inst, acp_session_id: "parent")

      {:ok, %{sessions_applied: 2, interactions_applied: 1}} = Ingest.upsert_instance_index(%{
        instance_id: inst.id,
        sessions: [
          %{
            thread_id: thread.id,
            session_id: "parent",
            title: "agent title",
            revision: 2,
            cwd: "/home/agent/console",
            foreground: %{state: :FOREGROUND_STATE_KIND_RUNNING},
            config_options: [%{id: "mode", name: "Mode", current_value: "code", options: [%{value: "code"}]}],
            available_commands: [%{name: "review", input: %{hint: "a branch"}}],
            queued_prompts: [%{
              prompt_id: "p2",
              content: [%{text: %{text: "and then this"}}, %{resource_link: %{name: "a.png", uri: "file:///a.png"}}],
              queued_at: %{seconds: 1_700_000_000, nanos: 0}
            }]
          },
          %{session_id: "child", kind: :SESSION_KIND_SUBAGENT, parent_session_id: "parent", parent_tool_call_id: "task-1", agent: :claude, status: :active, revision: 1}
        ],
        interactions: [
          %{
            interaction_id: "int-1",
            session_id: "parent",
            kind: :INTERACTION_KIND_PERMISSION,
            state: :INTERACTION_STATE_PENDING,
            title: "run rm -rf",
            permission: %{
              options: [%{option_id: "allow", name: "Allow", kind: "allow_once"}],
              tool_call: %{
                tool_call_id: "tc-1",
                title: "Bash",
                kind: "execute",
                raw_input: %{"command" => "rm -rf build"},
                content: [%{block: %{text: %{text: "Deletes the build dir"}}}]
              }
            },
            review: %{verdict: "ask", confidence: 0.9, risk: "destructive", model: "openai/gpt-6-luna", escalation: "the reviewer wants you to decide"},
            revision: 1
          }
        ],
        aggregate: %{revision: 3, foreground: :running, running_threads: 1, checkouts: [%{path: "~/console", branch: "main"}]}
      }, inst.devbox.cluster)

      updated = refetch(thread)
      assert updated.title == "agent title"
      assert updated.cwd == "~/console"
      assert updated.foreground_state == :running
      assert [%{config_id: "mode", current_value: "code"}] = updated.config_options
      assert [%{name: "review", input_hint: "a branch"}] = updated.available_commands
      assert [%{prompt_id: "p2", text: "and then this", attachments: ["a.png"], queued_at: %DateTime{}}] = updated.queued_prompts

      child = Console.Repo.get_by!(DevboxInstanceSession, acp_session_id: "child")
      assert child.kind == :subagent
      assert child.parent_id == thread.id
      assert child.parent_tool_call_id == "task-1"

      interaction = Console.Repo.get_by!(DevboxInstanceInteraction, external_id: "int-1")
      assert interaction.session_id == thread.id
      assert interaction.kind == :permission
      assert [%{option_id: "allow"}] = interaction.options
      assert %{
        tool_call_id: "tc-1",
        kind: "execute",
        raw_input: %{"command" => "rm -rf build"},
        content: [%{type: :content, content: %{type: :text, text: "Deletes the build dir"}}]
      } = Console.Devboxes.Acp.tool_call(interaction.tool_call)
      assert %{verdict: "ask", risk: "destructive", escalation: "the reviewer wants you to decide"} = interaction.review

      inst = refetch(inst)
      assert inst.index_revision == 3
      assert inst.running_threads == 1
      assert [%{path: "~/console", branch: "main"}] = inst.checkouts

      assert_receive {:event, %PubSub.DevboxInstanceIndexUpdated{item: %DevboxInstance.IndexDelta{revision: 3, sessions: [_, _], interactions: [_]}}}
      assert_receive {:event, %PubSub.DevboxThreadUpdated{}}
      assert_receive {:event, %PubSub.DevboxInstanceUpdated{item: %DevboxInstance{running_threads: 1}}}
    end

    test "it broadcasts the instance when its turns finish, but not for an unchanged aggregate" do
      inst = insert(:devbox_instance, running_threads: 2, index_revision: 1)
      cluster = inst.devbox.cluster

      {:ok, _} = Ingest.upsert_instance_index(%{instance_id: inst.id, aggregate: %{revision: 2, running_threads: 2}}, cluster)
      refute_receive {:event, %PubSub.DevboxInstanceUpdated{}}

      {:ok, _} = Ingest.upsert_instance_index(%{instance_id: inst.id, aggregate: %{revision: 3, running_threads: 0}}, cluster)
      assert_receive {:event, %PubSub.DevboxInstanceUpdated{item: %DevboxInstance{id: id, running_threads: 0}}}
      assert id == inst.id
      assert refetch(inst).running_threads == 0
    end

    test "it files a subagent's interaction under the subagent, not its top-level thread" do
      inst = insert(:devbox_instance)
      thread = insert(:devbox_instance_session, instance: inst, acp_session_id: "parent")

      {:ok, %{interactions_applied: 1}} = Ingest.upsert_instance_index(%{
        instance_id: inst.id,
        sessions: [
          %{session_id: "child", kind: :SESSION_KIND_SUBAGENT, parent_session_id: "parent", agent: :claude, status: :active, revision: 1}
        ],
        interactions: [%{
          interaction_id: "int-sub",
          thread_id: thread.id,
          session_id: "child",
          kind: :INTERACTION_KIND_PERMISSION,
          state: :INTERACTION_STATE_PENDING,
          tool_call_id: "tc-sub",
          revision: 1
        }]
      }, inst.devbox.cluster)

      child = Console.Repo.get_by!(DevboxInstanceSession, acp_session_id: "child")
      assert Console.Repo.get_by!(DevboxInstanceInteraction, external_id: "int-sub").session_id == child.id
    end

    test "it truncates overlong session and interaction titles instead of rejecting the batch" do
      inst = insert(:devbox_instance)
      thread = insert(:devbox_instance_session, instance: inst, acp_session_id: "parent")
      long = String.duplicate("echo x; ", 100)

      {:ok, %{sessions_applied: 1, interactions_applied: 1}} = Ingest.upsert_instance_index(%{
        instance_id: inst.id,
        sessions: [%{thread_id: thread.id, session_id: "parent", title: long, revision: 1}],
        interactions: [%{
          interaction_id: "int-long",
          session_id: "parent",
          kind: :INTERACTION_KIND_PERMISSION,
          state: :INTERACTION_STATE_PENDING,
          title: long,
          revision: 1
        }]
      }, inst.devbox.cluster)

      assert refetch(thread).title == String.slice(long, 0, 255)
      assert Console.Repo.get_by!(DevboxInstanceInteraction, external_id: "int-long").title == String.slice(long, 0, 255)
    end

    test "it truncates titles by codepoint, which multi-codepoint graphemes outnumber" do
      inst = insert(:devbox_instance)
      thread = insert(:devbox_instance_session, instance: inst, acp_session_id: "parent")
      # 200 graphemes, 400 codepoints
      long = String.duplicate("e\u0301", 200)

      {:ok, %{sessions_applied: 1, interactions_applied: 1}} = Ingest.upsert_instance_index(%{
        instance_id: inst.id,
        sessions: [%{thread_id: thread.id, session_id: "parent", title: long, revision: 1}],
        interactions: [%{
          interaction_id: "int-accents",
          session_id: "parent",
          kind: :INTERACTION_KIND_PERMISSION,
          state: :INTERACTION_STATE_PENDING,
          title: long,
          revision: 1
        }]
      }, inst.devbox.cluster)

      assert length(String.codepoints(refetch(thread).title)) == 255
      interaction = Console.Repo.get_by!(DevboxInstanceInteraction, external_id: "int-accents")
      assert length(String.codepoints(interaction.title)) == 255
    end

    test "it links a subagent indexed before its parent, in the same batch or a later one" do
      inst = insert(:devbox_instance)
      cluster = inst.devbox.cluster

      {:ok, %{sessions_applied: 3}} = Ingest.upsert_instance_index(%{
        instance_id: inst.id,
        sessions: [
          %{session_id: "child", kind: :SESSION_KIND_SUBAGENT, parent_session_id: "parent", status: :active, revision: 1},
          %{session_id: "parent", kind: :thread, status: :active, revision: 1},
          %{session_id: "orphan", kind: :SESSION_KIND_SUBAGENT, parent_session_id: "late", status: :active, revision: 1}
        ]
      }, cluster)

      parent = Console.Repo.get_by!(DevboxInstanceSession, acp_session_id: "parent")
      assert Console.Repo.get_by!(DevboxInstanceSession, acp_session_id: "child").parent_id == parent.id
      refute Console.Repo.get_by!(DevboxInstanceSession, acp_session_id: "orphan").parent_id

      {:ok, _} = Ingest.upsert_instance_index(%{
        instance_id: inst.id,
        sessions: [%{session_id: "late", kind: :thread, status: :active, revision: 1}]
      }, cluster)

      late = Console.Repo.get_by!(DevboxInstanceSession, acp_session_id: "late")
      assert Console.Repo.get_by!(DevboxInstanceSession, acp_session_id: "orphan").parent_id == late.id
    end

    test "it skips rows with older revisions" do
      inst = insert(:devbox_instance, index_revision: 10)
      thread = insert(:devbox_instance_session, instance: inst, revision: 5, title: "current")

      {:ok, %{sessions_applied: 0}} = Ingest.upsert_instance_index(%{
        instance_id: inst.id,
        sessions: [%{thread_id: thread.id, title: "old", revision: 4}],
        aggregate: %{revision: 9, running_threads: 7}
      }, inst.devbox.cluster)

      assert refetch(thread).title == "current"
      assert refetch(inst).running_threads == 0
      refute_receive {:event, %PubSub.DevboxInstanceIndexUpdated{}}
      refute_receive {:event, %PubSub.DevboxInstanceUpdated{}}
    end

    test "a failed row rolls back the whole batch" do
      inst = insert(:devbox_instance)
      thread = insert(:devbox_instance_session, instance: inst)

      {:error, _} = Ingest.upsert_instance_index(%{
        instance_id: inst.id,
        sessions: [%{thread_id: thread.id, title: "rolled back", revision: 1}],
        interactions: [%{interaction_id: "no-kind", thread_id: thread.id, state: :pending, revision: 1}],
        aggregate: %{revision: 1, running_threads: 1}
      }, inst.devbox.cluster)

      refute refetch(thread).title == "rolled back"
      assert refetch(inst).running_threads == 0
    end

    test "it rejects other clusters' instances" do
      inst = insert(:devbox_instance)
      thread = insert(:devbox_instance_session, instance: inst)

      {:error, _} = Ingest.upsert_instance_index(%{instance_id: inst.id, sessions: [%{thread_id: thread.id, title: "nope", revision: 1}]}, insert(:cluster))

      refute refetch(thread).title == "nope"
    end

    test "it charges only proxy usage deltas to the workbench budget" do
      wb = insert(:workbench, budget: %Workbench.Budget{enabled: true, maximum: 1_000, min_free: 1, unit: :token, last: 1_000, last_updated: DateTime.utc_now()})
      inst = insert(:devbox_instance, workbench: wb)
      thread = insert(:devbox_instance_session, instance: inst)
      sub = insert(:devbox_instance_session, instance: inst)
      direct = insert(:devbox_instance_session, instance: inst, agent: :agy)

      {:ok, _} = Ingest.upsert_instance_index(%{
        instance_id: inst.id,
        sessions: [
          %{thread_id: thread.id, revision: 1, usage: %{total_tokens: 100, cost: %{amount: 0.5}}},
          %{thread_id: sub.id, revision: 1, usage: %{total_tokens: 500, billing: :BILLING_MODE_SUBSCRIPTION}},
          %{thread_id: direct.id, revision: 1, usage: %{total_tokens: 200, billing: :BILLING_MODE_API_KEY}}
        ]
      }, inst.devbox.cluster)

      assert refetch(direct).billing == "api_key"
      assert refetch(wb).budget.last == 900

      second = %{instance_id: inst.id, sessions: [%{thread_id: thread.id, revision: 2, usage: %{total_tokens: 150, cost: %{amount: 0.75}}}]}
      {:ok, _} = Ingest.upsert_instance_index(second, inst.devbox.cluster)
      {:ok, %{sessions_applied: 0}} = Ingest.upsert_instance_index(second, inst.devbox.cluster)

      assert refetch(wb).budget.last == 850
    end

    test "a thread call's row applies like a report: charged once, older than a stored report it's skipped, only ever to its own thread" do
      wb = insert(:workbench, budget: %Workbench.Budget{enabled: true, maximum: 1_000, min_free: 1, unit: :token, last: 1_000, last_updated: DateTime.utc_now()})
      inst = insert(:devbox_instance, workbench: wb)
      thread = insert(:devbox_instance_session, instance: inst, acp_session_id: nil)
      other = insert(:devbox_instance_session, instance: inst, foreground_state: :idle)
      row = %{thread_id: other.id, revision: 2, foreground: %{state: :FOREGROUND_STATE_KIND_RUNNING},
              usage: %{total_tokens: 100, cost: %{amount: 0.5}}}

      {:ok, applied} = Ingest.apply_thread_row(thread, row)

      assert applied.id == thread.id
      assert applied.foreground_state == :running
      assert refetch(other).foreground_state == :idle
      # the usage it carried is spent, as an index report's would be
      assert refetch(wb).budget.last == 900
      assert_receive {:event, %PubSub.DevboxThreadUpdated{item: %{id: id}}}
      assert id == thread.id

      # the box's report of the same revision is already applied, so it's neither written nor charged again
      report = %{instance_id: inst.id, sessions: [%{row | thread_id: thread.id}]}
      {:ok, %{sessions_applied: 0}} = Ingest.upsert_instance_index(report, inst.devbox.cluster)
      assert refetch(wb).budget.last == 900

      # and a newer report stored first wins over an older row
      {:ok, _} = Ingest.upsert_instance_index(%{instance_id: inst.id, sessions: [
        %{thread_id: thread.id, revision: 4, foreground: %{state: :FOREGROUND_STATE_KIND_REQUIRES_ACTION}}
      ]}, inst.devbox.cluster)
      {:ok, stale} = Ingest.apply_thread_row(thread, %{row | revision: 3})
      assert stale.foreground_state == :requires_action
      assert stale.revision == 4
    end

    test "it stores the token breakdown the daemon reports" do
      inst = insert(:devbox_instance)
      thread = insert(:devbox_instance_session, instance: inst)

      usage = %Devbox.V1.Usage{
        used: 2_000,
        size: 200_000,
        cost: %Devbox.V1.Cost{amount: 1.5, currency: "USD"},
        input_tokens: 120,
        output_tokens: 45,
        cached_tokens: 750,
        reasoning_tokens: 10,
        total_tokens: 925
      }

      {:ok, %{sessions_applied: 1}} = Ingest.upsert_instance_index(%{
        instance_id: inst.id,
        sessions: [%{thread_id: thread.id, revision: 1, usage: usage}]
      }, inst.devbox.cluster)

      %{usage: stored} = refetch(thread)
      assert stored.input_tokens == 120
      assert stored.output_tokens == 45
      assert stored.cached_tokens == 750
      assert stored.reasoning_tokens == 10
      assert stored.total_tokens == 925
      assert stored.context_used == 2_000
      assert stored.context_size == 200_000
      assert stored.total_cost == 1.5
      assert stored.currency == "USD"
    end
  end

  describe "#publish_instance_deltas/2" do
    test "it broadcasts deltas for owned instances only" do
      inst = insert(:devbox_instance)
      other = insert(:devbox_instance)

      :ok = Ingest.publish_instance_deltas([
        %{instance_id: inst.id, session_id: "s", entity_id: "e1", op: :DELTA_OP_APPEND, payload_json: ~s({"text": "hi"}), seq: 3, stream: "run-1"},
        %{instance_id: other.id, op: :append}
      ], inst.devbox.cluster)

      assert_receive {:event, %PubSub.DevboxInstanceDeltaCreated{item: %DevboxInstance.Delta{} = delta}}
      assert delta.instance_id == inst.id
      assert delta.op == :append
      assert delta.payload == %{"text" => "hi"}
      assert delta.seq == 3
      assert delta.stream == "run-1"
      refute_receive {:event, %PubSub.DevboxInstanceDeltaCreated{}}
    end
  end

  describe "#get_instance_credentials/3" do
    test "it mints ai proxy and console credentials" do
      inst = insert(:devbox_instance)

      {:ok, [proxy, console]} = Ingest.get_instance_credentials(inst.id, [
        %{kind: :CREDENTIAL_KIND_AI_PROXY},
        %{kind: :console}
      ], inst.devbox.cluster)

      assert proxy.kind == :ai_proxy
      {:ok, _} = Console.Devboxes.Credentials.verify(proxy.token, "ai_proxy")
      {:error, _} = Console.Devboxes.Credentials.verify(proxy.token, "workbench_mcp")
      assert console.kind == :console
      assert DateTime.compare(proxy.refresh_after, proxy.expires_at) == :lt
    end

    test "it returns a typed error for unsupported kinds" do
      inst = insert(:devbox_instance)

      {:error, %{extensions: %{code: "UNSUPPORTED"}}} =
        Ingest.get_instance_credentials(inst.id, [%{kind: :CREDENTIAL_KIND_UNSPECIFIED}], inst.devbox.cluster)
    end

    test "oidc without cloud identities is an error" do
      inst = insert(:devbox_instance)

      {:error, "devbox " <> _} = Ingest.get_instance_credentials(inst.id, [%{kind: :CREDENTIAL_KIND_OIDC}], inst.devbox.cluster)
    end

    test "ended instances get no credentials" do
      inst = insert(:devbox_instance, status: :completed)

      {:error, _} = Ingest.get_instance_credentials(inst.id, [%{kind: :ai_proxy}], inst.devbox.cluster)
    end

    test "clusters no longer configured for agents get no credentials" do
      inst = insert(:devbox_instance)
      {:ok, cluster} = Console.Repo.update(Ecto.Changeset.change(inst.devbox.cluster, allow_agents: false))

      {:error, msg} = Ingest.get_instance_credentials(inst.id, [%{kind: :ai_proxy}], cluster)
      assert msg == "this cluster has not been configured to support agent workloads"

      {:error, ^msg} = Ingest.get_devbox_credentials(inst.devbox_id, [%{kind: :scm}], cluster)
    end
  end

  describe "#devbox_pull_request/4" do
    test "it still records the pull request when its caller is killed mid-create, and asks the scm to adopt on retry" do
      insert(:scm_connection, default: true)
      inst = insert(:devbox_instance)
      thread = insert(:devbox_instance_session, instance: inst)
      me = self()

      expect(Console.Deployments.Pr.Dispatcher, :pr, fn _, _, _, _, _, _, opts ->
        assert opts[:adopt_existing]
        send(me, :scm_called)
        receive do: (:continue -> :ok)
        {:ok, %{url: "https://github.com/pluralsh/console/pull/7", title: "a pr"}}
      end)

      # stands in for the grpc handler, killed when the gateway's MCP client hangs up
      caller = spawn(fn ->
        # a grpc handler isn't a test process, but needs this one's db sandbox and mocks
        Process.put(:"$callers", [me])
        Ingest.devbox_pull_request(%{attributes: %{
          repository: "https://github.com/pluralsh/console.git", title: "a pr", body: "",
          base_branch: "main", head_branch: "devbox/branch"
        }}, inst.id, thread.id, inst.devbox.cluster)
      end)

      assert_receive :scm_called, 5_000
      [task] = Task.Supervisor.children(Console.Devboxes.TaskSupervisor)
      Process.exit(caller, :kill)
      ref = Process.monitor(task)
      send(task, :continue)
      assert_receive {:DOWN, ^ref, _, _, _}, 5_000

      pr = Console.Repo.get_by!(Console.Schema.PullRequest, url: "https://github.com/pluralsh/console/pull/7")
      assert pr.devbox_instance_id == inst.id
      assert pr.source == :mcp
    end

    test "it creates an attributed pull request" do
      insert(:scm_connection, default: true)
      inst = insert(:devbox_instance)
      thread = insert(:devbox_instance_session, instance: inst)
      subagent = insert(:devbox_instance_session, instance: inst, kind: :subagent, parent: thread)

      expect(Console.Deployments.Pr.Dispatcher, :pr, fn conn, "a pr", "a body", "https://github.com/pluralsh/console.git", "main", "devbox/branch", opts ->
        assert conn.commit_shas == %{"devbox/branch" => "head-sha", "main" => "base-sha"}
        assert opts[:draft]
        assert opts[:labels] == ["devbox"]
        {:ok, %{url: "https://github.com/pluralsh/console/pull/1", title: "a pr"}}
      end)

      {:ok, pr} = Ingest.devbox_pull_request(%{
        attributes: %{
          repository: "https://github.com/pluralsh/console.git",
          title: "a pr",
          body: "a body",
          base_branch: "main",
          head_branch: "devbox/branch",
          draft: true,
          labels: ["devbox"],
          difficulty: %{change_type: "GITOPS", lines: 42},
          commit_shas: [%{branch: "devbox/branch", sha: "head-sha"}, %{branch: "main", sha: "base-sha"}]
        },
        tool_call_id: "tc-1"
      }, inst.id, subagent.id, inst.devbox.cluster)

      assert pr.source == :mcp
      assert pr.devbox_id == inst.devbox_id
      assert pr.devbox_instance_id == inst.id
      assert pr.devbox_instance_session_id == thread.id
      assert pr.workbench_id == inst.workbench_id
      assert pr.difficulty.type == :gitops
      assert pr.difficulty.lines == 42
      assert pr.labels == ["devbox"]
      assert pr.metadata["tool_call_id"] || pr.metadata[:tool_call_id]
      assert_receive {:event, %PubSub.PullRequestCreated{}}
      assert_receive {:event, %PubSub.DevboxInstanceDeltaCreated{item: %{op: :pull_request}}}
    end

    test "it claims a record the scm webhook created first, keeping its flow" do
      insert(:scm_connection, default: true)
      inst = insert(:devbox_instance)
      thread = insert(:devbox_instance_session, instance: inst)
      flow = insert(:flow)
      url = "https://github.com/pluralsh/console/pull/3"

      # the webhook for a pr whose body links a flow lands before the dispatcher call returns
      expect(Console.Deployments.Pr.Dispatcher, :pr, fn _, _, _, _, _, _, _ ->
        {:ok, webhook} = Console.Deployments.Git.upsert_pull_request(%{flow_id: flow.id, title: "a pr", status: :open}, url)
        refute webhook.devbox_instance_id
        {:ok, %{url: url, title: "a pr"}}
      end)

      {:ok, pr} = Ingest.devbox_pull_request(%{
        attributes: %{
          repository: "https://github.com/pluralsh/console.git",
          title: "a pr",
          body: "Plural Flow: console",
          base_branch: "main",
          head_branch: "devbox/branch"
        },
        tool_call_id: "tc-2"
      }, inst.id, thread.id, inst.devbox.cluster)

      assert pr.url == url
      assert pr.flow_id == flow.id
      assert pr.source == :mcp
      assert pr.devbox_id == inst.devbox_id
      assert pr.devbox_instance_id == inst.id
      assert pr.devbox_instance_session_id == thread.id
      assert pr.metadata["tool_call_id"] == "tc-2"
      assert Console.Repo.aggregate(Console.Schema.PullRequest, :count) == 1
      assert {:ok, [%{url: ^url}]} = Ingest.list_devbox_pull_requests(inst.id, nil, inst.devbox.cluster)
      assert_receive {:event, %PubSub.PullRequestUpdated{item: %{url: ^url, fresh: true, devbox_instance_id: id}}}
      assert id == inst.id
      assert_receive {:event, %PubSub.DevboxInstanceDeltaCreated{item: %{op: :pull_request}}}
    end

    test "a managed run claims the webhook record without losing its flow or metadata" do
      insert(:scm_connection, default: true)
      user = insert(:user)
      wb = insert(:workbench, read_bindings: [%{user_id: user.id}])
      inst = insert(:devbox_instance, user: user, workbench: wb)
      thread = insert(:devbox_instance_session, instance: inst)
      run = insert_devbox_run( user: user, runner_type: :devbox, devbox_instance_id: inst.id,
        devbox_instance_session_id: thread.id)
      flow = insert(:flow)
      webhook = insert(:pull_request, flow: flow, url: "https://github.com/pluralsh/console/pull/42", metadata: %{"provider" => "github"})
      attrs = %{title: "Change", repository: run.repository, base_branch: "main", head_branch: "devbox/run-#{run.id}"}
      expect(Console.Deployments.Pr.Dispatcher, :pr, fn _, _, _, _, _, _, _ ->
        {:ok, %{url: webhook.url, title: attrs.title}}
      end)

      assert {:ok, pr} = Ingest.devbox_pull_request(%{attributes: attrs, tool_call_id: "tc-3"}, inst.id, thread.id, inst.devbox.cluster)
      assert pr.id == webhook.id
      assert pr.flow_id == flow.id
      assert pr.agent_run_id == run.id
      assert pr.devbox_instance_session_id == thread.id
      assert %{"provider" => "github", "tool_call_id" => "tc-3"} = pr.metadata
    end

    test "a matching URL cannot transfer a PR from another instance or run" do
      insert(:scm_connection, default: true)
      inst = insert(:devbox_instance)
      other = insert(:devbox_instance)
      run = insert(:agent_run)
      attrs = %{repository: "https://github.com/pluralsh/console.git", title: "Change", base_branch: "main", head_branch: "feature"}

      for existing <- [insert(:pull_request, devbox_instance_id: other.id, source: :egress),
                       insert(:pull_request, agent_run_id: run.id)] do
        expect(Console.Deployments.Pr.Dispatcher, :pr, fn _, _, _, _, _, _, _ ->
          {:ok, %{url: existing.url, title: attrs.title}}
        end)

        assert {:error, "pull request already belongs to another source"} =
          Ingest.devbox_pull_request(attrs, inst.id, nil, inst.devbox.cluster)
        unchanged = refetch(existing)
        assert unchanged.devbox_instance_id == existing.devbox_instance_id
        assert unchanged.agent_run_id == existing.agent_run_id
      end
    end

    test "it enforces the repository allowlist" do
      inst = insert(:devbox_instance, devbox: insert(:devbox, allowed_repositories: ["https://github.com/pluralsh/other"]))

      {:error, _} = Ingest.devbox_pull_request(%{
        repository: "https://github.com/pluralsh/console.git",
        title: "a pr",
        base_branch: "main",
        head_branch: "b"
      }, inst.id, nil, inst.devbox.cluster)
    end
  end

  describe "#report_observed_pull_request/2" do
    test "it records egress-observed pull requests once" do
      inst = insert(:devbox_instance)
      url = "https://github.com/pluralsh/console/pull/2"

      {:ok, %{pull_request: pr, created: true}} = Ingest.report_observed_pull_request(%{
        instance_id: inst.id,
        url: url,
        repository: "pluralsh/console",
        number: 2
      }, inst.devbox.cluster)

      assert pr.source == :egress
      assert pr.title == "pluralsh/console #2"
      assert pr.devbox_instance_id == inst.id

      {:ok, %{pull_request: %PullRequest{id: id}, created: false}} =
        Ingest.report_observed_pull_request(%{instance_id: inst.id, url: url}, inst.devbox.cluster)
      assert id == pr.id
    end
  end

  describe "#enum/2" do
    test "it normalizes proto enums" do
      assert Ingest.enum(:INSTANCE_STATUS_RUNNING, "instance_status_") == :running
      assert Ingest.enum(:running, "instance_status_") == :running
      assert Ingest.enum(:INSTANCE_STATUS_UNSPECIFIED, "instance_status_") == nil
      assert Ingest.enum("INSTANCE_STATUS_SOMETHING_UNKNOWN_XYZ", "instance_status_") == nil
    end
  end

  # A ReportSnapshot request as the gateway sends it, decoded the way the gRPC server decodes it.
  defp reported_snapshot(snapshot, revision) do
    %Devbox.V1.ReportSnapshotRequest{
      snapshot_id: snapshot.id,
      state: :SNAPSHOT_STATE_SUCCEEDED,
      snapshot: %Devbox.V1.SnapshotRef{
        snapshot_id: snapshot.id,
        tag: "registry/x@sha256:1",
        template_revision: revision,
        fidelity: :SNAPSHOT_FIDELITY_FILESYSTEM
      }
    }
    |> Console.GRPC.Devbox.Proto.to_map()
  end
end
