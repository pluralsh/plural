// Package plans finds the plan documents coding agents write. A plan is markdown an agent keeps outside the
// repositories, in a place its harness picks:
//
//	claude    ~/.claude/plans/<slug>.md
//	opencode  <worktree>/.opencode/plans/<ts>-<slug>.md, or ~/.local/share/opencode/plans/ outside a git repository
//	gemini    ~/.gemini/tmp/<project>/plans/<name>.md
//	any       ~/.threads/<id>/.plans/<name>.md, where agents with no plan file of their own are told to keep plans
//
// Codex and Pi write none. Most of these directories are shared by every thread, so the thread a plan belongs to
// comes from its tool calls (FromToolCall), not from where it lives.
package plans

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"google.golang.org/protobuf/types/known/timestamppb"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/internal/fsutil"
)

// Dir is the directory under a thread's directory where plans without an agent file of their own are kept.
const Dir = ".plans"

// titleScan bounds how much of a plan is read to find its title.
const titleScan = 4 << 10

var planPaths = []*regexp.Regexp{
	regexp.MustCompile(`(?i)/\.claude/plans/[^/]+\.md$`),
	regexp.MustCompile(`(?i)/\.opencode/plans/[^/]+\.md$`),
	regexp.MustCompile(`(?i)/opencode/plans/[^/]+\.md$`),
	regexp.MustCompile(`(?i)/\.gemini/tmp/[^/]+/plans/[^/]+\.md$`),
	regexp.MustCompile(`(?i)/\.plans/[^/]+\.md$`),
}

// IsPath is whether an absolute path is where an agent keeps plans.
func IsPath(p string) bool {
	p = filepath.ToSlash(p)
	for _, re := range planPaths {
		if re.MatchString(p) {
			return true
		}
	}
	return false
}

// FromToolCall returns the plan files an ACP tool call touched, in the places an agent reports a file: its
// locations, its diff content, and the path in its raw input. Paths outside home are dropped.
func FromToolCall(home string, body map[string]any) []string {
	seen := map[string]bool{}
	var out []string
	add := func(v any) {
		p, _ := v.(string)
		if p == "" {
			return
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(home, p)
		}
		p = filepath.Clean(p)
		if !seen[p] && fsutil.Within(home, p) && IsPath(p) {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, l := range asSlice(body["locations"]) {
		add(asMap(l)["path"])
	}
	for _, c := range asSlice(body["content"]) {
		add(asMap(c)["path"])
	}
	in := asMap(body["rawInput"])
	for _, k := range []string{"file_path", "filePath", "path"} {
		add(in[k])
	}
	return out
}

// ThreadDirs are the directories only one thread writes plans to: its own .plans, and each worktree's
// .opencode/plans. worktrees are absolute.
func ThreadDirs(home, threadDir string, worktrees []string) []string {
	dirs := make([]string, 0, 1+len(worktrees))
	dirs = append(dirs, filepath.Join(threadDir, Dir))
	for _, w := range worktrees {
		dirs = append(dirs, filepath.Join(w, ".opencode", "plans"))
	}
	return dirs
}

// Scan lists the markdown files in dirs, which need not exist.
func Scan(dirs []string) []string {
	var out []string
	for _, d := range dirs {
		des, err := os.ReadDir(d)
		if err != nil {
			continue
		}
		for _, de := range des {
			if !de.IsDir() && strings.EqualFold(filepath.Ext(de.Name()), ".md") {
				out = append(out, filepath.Join(d, de.Name()))
			}
		}
	}
	return out
}

// Describe reads a plan's file into a PlanDoc, or reports false when it's gone, isn't a regular file, or resolves
// (through a symlink) to somewhere outside home: a plan directory is written by agents, and its title is read
// into a response any workbench reader gets, so it must never come from a file the file API wouldn't serve.
func Describe(home, path, threadID string, agent devboxv1.AgentType) (*devboxv1.PlanDoc, bool) {
	real, err := fsutil.ResolveWithin(home, path)
	if err != nil {
		return nil, false
	}
	info, err := os.Stat(real)
	if err != nil || !info.Mode().IsRegular() {
		return nil, false
	}
	return &devboxv1.PlanDoc{
		Path: path, Title: title(real), ThreadId: threadID, Agent: agent,
		Size: info.Size(), ModifiedAt: timestamppb.New(info.ModTime()),
	}, true
}

// title is a plan's first heading or line, else its file name made readable.
func title(path string) string {
	if f, err := os.Open(path); err == nil {
		buf := make([]byte, titleScan)
		n, _ := f.Read(buf)
		f.Close()
		for _, line := range strings.Split(string(buf[:n]), "\n") {
			if t := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(line), "#")); t != "" {
				return truncate(t, 120)
			}
		}
	}
	return nameOf(path)
}

var leadingNumbers = regexp.MustCompile(`^[\d-]+([a-zA-Z])`)

func nameOf(path string) string {
	base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	base = leadingNumbers.ReplaceAllString(base, "$1")
	base = strings.NewReplacer("-", " ", "_", " ").Replace(base)
	if base = strings.TrimSpace(base); base != "" {
		return base
	}
	return filepath.Base(path)
}

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}

// Sort orders plans newest modified first, then by path.
func Sort(docs []*devboxv1.PlanDoc) {
	sort.SliceStable(docs, func(i, j int) bool {
		a, b := docs[i].GetModifiedAt().AsTime(), docs[j].GetModifiedAt().AsTime()
		if !a.Equal(b) {
			return a.After(b)
		}
		return docs[i].GetPath() < docs[j].GetPath()
	})
}

func asMap(v any) map[string]any { m, _ := v.(map[string]any); return m }
func asSlice(v any) []any        { s, _ := v.([]any); return s }
