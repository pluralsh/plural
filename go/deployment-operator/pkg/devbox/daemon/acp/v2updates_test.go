package acp

import (
	"testing"
	"time"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
)

// replayV2 normalizes v2 session updates into one session's store, as the daemon does for an ACP v2 agent.
func replayV2(t *testing.T, updates ...Object) (*Store, []Change) {
	t.Helper()
	n := NewNormalizer(2, NoLineage{})
	st := NewStore("s1", 0)
	var all []Change
	for _, u := range updates {
		for _, ch := range n.Normalize("s1", u) {
			all = append(all, ch)
			if ch.Kind == ChangeAppend || ch.Kind == ChangePatch {
				st.Apply(ch, time.Now())
			}
		}
	}
	return st, all
}

// A command as codex-acp sends it over ACP v2 (toV2TerminalUpdates): the terminal opened with its command, output
// streamed as terminal_output_chunk, then its exit.
func TestV2TerminalOutputStreams(t *testing.T) {
	st, changes := replayV2(t,
		Object{"sessionUpdate": "tool_call_update", "toolCallId": "call-1", "title": "ls -a", "kind": "execute", "status": "in_progress",
			"content": []any{map[string]any{"type": "terminal", "terminalId": "call-1"}}},
		Object{"sessionUpdate": "terminal_update", "terminalId": "call-1", "command": "ls -a", "cwd": "/work"},
		Object{"sessionUpdate": "terminal_update", "terminalId": "call-1", "output": map[string]any{"data": ""}},
		Object{"sessionUpdate": "terminal_output_chunk", "terminalId": "call-1", "data": "AGENTS.md\n"},
		Object{"sessionUpdate": "terminal_output_chunk", "terminalId": "call-1", "data": "README.md\n"},
		Object{"sessionUpdate": "terminal_update", "terminalId": "call-1", "exitStatus": map[string]any{"exitCode": 0, "signal": nil}},
	)
	for _, ch := range changes {
		if ch.EntityType == devboxv1.EntityType_ENTITY_TYPE_UNKNOWN {
			t.Fatalf("an update became an unknown entity: %v", ch.Payload)
		}
	}
	term := terminalOf(st.Get(devboxv1.EntityType_ENTITY_TYPE_TERMINAL, "call-1").Body)
	if term.GetOutput() != "AGENTS.md\nREADME.md\n" || term.GetCommand() != "ls -a" || term.GetCwd() != "/work" {
		t.Fatalf("terminal = %v", term)
	}
	if term.GetExitStatus() == nil || term.GetExitStatus().GetExitCode() != 0 {
		t.Fatalf("exit = %v", term.GetExitStatus())
	}
}

// A command whose output didn't stream arrives whole with its exit, as {data}: it's the terminal's output, a string.
func TestV2TerminalOutputWholeAtExit(t *testing.T) {
	st, changes := replayV2(t,
		Object{"sessionUpdate": "terminal_update", "terminalId": "call-2", "command": "pwd"},
		Object{"sessionUpdate": "terminal_update", "terminalId": "call-2", "output": map[string]any{"data": "/work\n"},
			"exitStatus": map[string]any{"exitCode": 0}},
	)
	if out := terminalOf(st.Get(devboxv1.EntityType_ENTITY_TYPE_TERMINAL, "call-2").Body).GetOutput(); out != "/work\n" {
		t.Fatalf("output = %q", out)
	}
	// viewers apply the payload: it carries the string too
	if out := changes[len(changes)-1].Payload["output"]; out != "/work\n" {
		t.Fatalf("payload output = %#v", out)
	}
}

func TestV2TerminalOutputKeepsTheTail(t *testing.T) {
	big := make([]byte, TerminalOutputLimit)
	for i := range big {
		big[i] = 'a'
	}
	st, _ := replayV2(t,
		Object{"sessionUpdate": "terminal_output_chunk", "terminalId": "t", "data": string(big)},
		Object{"sessionUpdate": "terminal_output_chunk", "terminalId": "t", "data": "tail"},
	)
	body := st.Get(devboxv1.EntityType_ENTITY_TYPE_TERMINAL, "t").Body
	out := Str(body, "output")
	if len(out) != TerminalOutputLimit || out[len(out)-4:] != "tail" || !Bool(body, "truncated") {
		t.Fatalf("len %d truncated %v", len(out), Bool(body, "truncated"))
	}
}

func TestV2ToolCallContentChunksMergeText(t *testing.T) {
	text := func(s string) map[string]any {
		return map[string]any{"type": "content", "content": map[string]any{"type": "text", "text": s}}
	}
	st, _ := replayV2(t,
		Object{"sessionUpdate": "tool_call_update", "toolCallId": "c", "title": "read", "status": "in_progress"},
		Object{"sessionUpdate": "tool_call_content_chunk", "toolCallId": "c", "content": text("hello ")},
		Object{"sessionUpdate": "tool_call_content_chunk", "toolCallId": "c", "content": text("world")},
	)
	content := Arr(st.Get(devboxv1.EntityType_ENTITY_TYPE_TOOL_CALL, "c").Body, "content")
	if len(content) != 1 || Str(Obj(content[0].(map[string]any), "content"), "text") != "hello world" {
		t.Fatalf("content = %v", content)
	}
}

// updates that aren't transcript content never become entities
func TestV2NonContentUpdatesDropped(t *testing.T) {
	for _, kind := range []string{"cursor_update", "prompt_suggestions_update", "replay_complete"} {
		if _, changes := replayV2(t, Object{"sessionUpdate": kind}); len(changes) != 0 {
			t.Fatalf("%s produced %v", kind, changes)
		}
	}
}

func TestV2SessionMessageAndCompactionChunks(t *testing.T) {
	st, _ := replayV2(t,
		Object{"sessionUpdate": "session_message_chunk", "messageId": "m", "content": map[string]any{"type": "text", "text": "hi"}},
		Object{"sessionUpdate": "compaction_update", "compactionId": "k", "status": "in_progress"},
		Object{"sessionUpdate": "compaction_summary_chunk", "compactionId": "k", "content": map[string]any{"type": "text", "text": "summary"}},
	)
	if st.Get(devboxv1.EntityType_ENTITY_TYPE_SESSION_MESSAGE, "m") == nil {
		t.Fatal("no session message")
	}
	if summary := Arr(st.Get(devboxv1.EntityType_ENTITY_TYPE_COMPACTION, "k").Body, "summary"); len(summary) != 1 {
		t.Fatalf("summary = %v", summary)
	}
}
