package agents

import (
	"unicode/utf8"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/acp"
)

// metaTerminalLocked turns Zed's ACP terminal extension into a TERMINAL entity. codex-acp reports a command's output
// through it rather than the client terminal API (terminal/create): the tool call's content names a terminal
// ({"type": "terminal", "terminalId": ...}), and the tool call's own updates carry it in _meta, terminal_info
// opening it, terminal_output_delta chunks (or Zed's terminal_output, the whole output so far) streaming its output,
// and terminal_exit ending it. Without the entity the transcript has a terminal with no output.
func (m *Manager) metaTerminalLocked(s *session, toolCallID string, update acp.Object) {
	meta := acp.Obj(update, "_meta")
	if meta == nil {
		return
	}
	info := acp.Obj(meta, "terminal_info")
	// terminal_output_delta is a chunk; Zed's terminal_output is the whole output so far (as the agent-run harness
	// reads them, tool/acp's terminalOutput)
	out, delta := acp.Obj(meta, "terminal_output_delta"), true
	if out == nil {
		out, delta = acp.Obj(meta, "terminal_output"), false
	}
	exit := acp.Obj(meta, "terminal_exit")
	if info == nil && out == nil && exit == nil {
		return
	}
	id := toolCallID
	for _, o := range []acp.Object{info, out, exit} {
		if tid := acp.Str(o, "terminal_id"); tid != "" {
			id = tid
			break
		}
	}

	var prev acp.Object
	if e := s.store.Get(devboxv1.EntityType_ENTITY_TYPE_TERMINAL, id); e != nil {
		prev = e.Body
	}
	patch := acp.Object{}
	if info != nil && acp.Str(info, "cwd") != "" {
		patch["cwd"] = acp.Str(info, "cwd")
	}
	if acp.Str(prev, "command") == "" {
		if cmd := acp.Str(acp.Obj(update, "rawInput"), "command"); cmd != "" {
			patch["command"] = cmd
		}
	}
	switch {
	case out != nil && delta:
		output, truncated := appendTerminalOutput(acp.Str(prev, "output"), acp.Str(out, "data"), defaultTerminalOutputLimit)
		patch["output"] = output
		patch["truncated"] = truncated || acp.Bool(prev, "truncated")
	case out != nil:
		output, truncated := appendTerminalOutput("", acp.Str(out, "data"), defaultTerminalOutputLimit)
		patch["output"] = output
		patch["truncated"] = truncated
	case prev == nil:
		patch["output"] = ""
		patch["truncated"] = false
	}
	if exit != nil {
		status := acp.Object{}
		if code, ok := acp.Int(exit, "exit_code"); ok {
			status["exitCode"] = code
		}
		if sig := acp.Str(exit, "signal"); sig != "" {
			status["signal"] = sig
		}
		patch["exitStatus"] = status
	}
	if len(patch) == 0 {
		return
	}

	payload := acp.CloneJSON(patch).(map[string]any)
	payload["sessionUpdate"] = "terminal_update"
	payload["terminalId"] = id
	if m.applyEntityLocked(s, acp.Change{
		Kind: acp.ChangePatch, SessionID: s.id, EntityType: devboxv1.EntityType_ENTITY_TYPE_TERMINAL, EntityID: id,
		Patch: patch, Payload: payload, Complete: exit != nil,
	}) {
		m.markDirtyLocked(s)
	}
}

// appendTerminalOutput appends a chunk, keeping the last limit bytes (on a rune boundary) like a client terminal.
func appendTerminalOutput(prev, chunk string, limit int) (string, bool) {
	out := prev + chunk
	if limit <= 0 || len(out) <= limit {
		return out, false
	}
	cut := len(out) - limit
	for cut < len(out) && !utf8.RuneStart(out[cut]) {
		cut++
	}
	return out[cut:], true
}
