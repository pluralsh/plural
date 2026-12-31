package agents

import (
	"path/filepath"
	"testing"

	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/acp"
)

// testdata/codex-acp-2.12-command.json is what codex-acp 2.12.0 sent (ACP v1) for `echo ACP_OUTPUT_PROBE_123;
// uname -s; expr 6 \* 7`, run against the real adapter with the daemon's client capabilities: the terminal opened in
// the tool call's _meta, then its output (terminal_output_delta) and exit in one update. The transcript shows the
// command's output from the terminal entity the tool call names.
func TestCodexCommandOutputReachesTheTerminal(t *testing.T) {
	h := newManagerBilling(t, 2, subscription)
	s := h.create(t, "t1")
	fixture, err := filepath.Abs("testdata/codex-acp-2.12-command.json")
	if err != nil {
		t.Fatal(err)
	}

	h.prompt(t, s, "p1", "replay:"+fixture)
	var id string
	eventually(t, "terminal with output", func() bool {
		for key, e := range h.entities(s.GetSessionId()) {
			if term := e.GetTerminal(); term != nil && term.GetExitStatus() != nil {
				id = key
				return true
			}
		}
		return false
	})
	term := h.entities(s.GetSessionId())[id].GetTerminal()
	if term.GetOutput() != "ACP_OUTPUT_PROBE_123\nLinux\n42\n" {
		t.Fatalf("output = %q", term.GetOutput())
	}
	if term.GetExitStatus().GetExitCode() != 0 {
		t.Fatalf("exit = %v", term.GetExitStatus())
	}
}

// codex-acp sends no command output to a client it takes for JetBrains AIR (which the native subagent advertisement
// makes it) unless the client asks for terminal_output_delta; the advertisement must not drop that ask.
func TestInitializeAsksForTerminalOutput(t *testing.T) {
	h := newManagerBilling(t, 2, subscription)
	h.create(t, "t1")

	inits := h.calls(t, acp.MethodInitialize)
	if len(inits) == 0 {
		t.Fatal("no initialize")
	}
	meta := acp.Obj(acp.Obj(inits[0], "clientCapabilities"), "_meta")
	if !acp.Bool(meta, acp.TerminalOutputDeltaCap) {
		t.Fatalf("client capabilities _meta = %v", meta)
	}
}
