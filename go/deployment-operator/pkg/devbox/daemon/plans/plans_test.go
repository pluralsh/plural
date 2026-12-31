package plans

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
)

func TestIsPath(t *testing.T) {
	for p, want := range map[string]bool{
		"/home/dev/.claude/plans/humble-otter.md":                   true,
		"/home/dev/.threads/t1/console/.opencode/plans/1700-fix.md": true,
		"/home/dev/.local/share/opencode/plans/1700-fix.md":         true,
		"/home/dev/.gemini/tmp/abc123/plans/plan.md":                true,
		"/home/dev/.threads/t1/.plans/plan.md":                      true,
		"/home/dev/console/README.md":                               false,
		"/home/dev/.claude/plans/notes.txt":                         false,
		"/home/dev/.claude/plans/nested/deep.md":                    false,
		"/home/dev/.claude/settings.json":                           false,
	} {
		if IsPath(p) != want {
			t.Errorf("IsPath(%q) = %v, want %v", p, !want, want)
		}
	}
}

func TestFromToolCall(t *testing.T) {
	home := "/home/dev"
	got := FromToolCall(home, map[string]any{
		"locations": []any{map[string]any{"path": "/home/dev/.claude/plans/a.md"}, map[string]any{"path": "/home/dev/console/main.go"}},
		"content":   []any{map[string]any{"type": "diff", "path": "/home/dev/.gemini/tmp/p/plans/b.md"}},
		"rawInput":  map[string]any{"file_path": "/home/dev/.claude/plans/a.md", "path": ".claude/plans/c.md"},
	})
	want := []string{"/home/dev/.claude/plans/a.md", "/home/dev/.gemini/tmp/p/plans/b.md", "/home/dev/.claude/plans/c.md"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	// a plan path outside the home directory is none of ours
	if got := FromToolCall(home, map[string]any{"locations": []any{map[string]any{"path": "/etc/.claude/plans/x.md"}}}); len(got) != 0 {
		t.Fatalf("outside home: %v", got)
	}
	if got := FromToolCall(home, nil); len(got) != 0 {
		t.Fatalf("nil body: %v", got)
	}
}

func TestDescribeAndScan(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, Dir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	a := write("1700-token-federation.md", "\n## Token federation\n\nbody")
	b := write("humble_otter.md", "")
	write("notes.txt", "x")

	scanned := Scan([]string{dir, filepath.Join(dir, "missing")})
	if len(scanned) != 2 {
		t.Fatalf("scanned %v, want the two markdown files", scanned)
	}
	doc, ok := Describe(home, a, "t1", devboxv1.AgentType_AGENT_TYPE_CLAUDE)
	if !ok || doc.GetTitle() != "Token federation" || doc.GetThreadId() != "t1" || doc.GetSize() == 0 {
		t.Fatalf("doc %v ok=%v", doc, ok)
	}
	if doc, _ := Describe(home, b, "t1", 0); doc.GetTitle() != "humble otter" {
		t.Fatalf("an empty plan is titled from its name, got %q", doc.GetTitle())
	}
	if _, ok := Describe(home, filepath.Join(dir, "gone.md"), "t1", 0); ok {
		t.Fatal("a missing plan is reported")
	}
	if _, ok := Describe(home, dir, "t1", 0); ok {
		t.Fatal("a directory is reported as a plan")
	}
}

func TestDescribeRefusesLinksOutOfHome(t *testing.T) {
	base := t.TempDir()
	home, outside := filepath.Join(base, "home"), filepath.Join(base, "outside")
	for _, d := range []string{filepath.Join(home, Dir), outside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	secret := filepath.Join(outside, "secret.md")
	inside := filepath.Join(home, "notes.md")
	for p, body := range map[string]string{secret: "api-key-123", inside: "# Inside"} {
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	escape, within := filepath.Join(home, Dir, "escape.md"), filepath.Join(home, Dir, "within.md")
	if err := os.Symlink(secret, escape); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(inside, within); err != nil {
		t.Fatal(err)
	}

	if doc, ok := Describe(home, escape, "t1", 0); ok {
		t.Fatalf("a link out of home was described: %v", doc)
	}
	if doc, ok := Describe(home, within, "t1", 0); !ok || doc.GetTitle() != "Inside" {
		t.Fatalf("a link within home: %v ok=%v", doc, ok)
	}
}
