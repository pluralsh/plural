package agents

import (
	"context"
	"path/filepath"
	"slices"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/acp"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/plans"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/workspace"
)

// notePlansLocked remembers the plan files a tool call touched on the thread it belongs to, so they outlive the
// store's eviction of old entities and a daemon restart.
func (m *Manager) notePlansLocked(s *session, e *acp.Entity) {
	t := m.rootThreadLocked(s)
	if t == nil {
		return
	}
	for _, p := range plans.FromToolCall(m.opts.Home, e.Body) {
		if !slices.Contains(t.planPaths, p) {
			t.planPaths = append(t.planPaths, p)
			t.dirty = true
		}
	}
}

// ListPlans implements the RPC: the plan documents threads wrote, newest first. Agents keep plans in shared
// directories (~/.claude/plans), so a plan belongs to the thread, or one of its subagents, whose tool calls touched
// it; the directories only one thread writes to (its .plans, its worktrees' .opencode/plans) are scanned as well.
// A plan found for several threads goes to the first that touched it.
func (m *Manager) ListPlans(_ context.Context, req *devboxv1.ListPlansRequest) (*devboxv1.ListPlansResponse, error) {
	type found struct {
		path   string
		thread *thread
	}
	m.mu.Lock()
	var paths []found
	seen := map[string]bool{}
	add := func(p string, t *thread) {
		if !seen[p] {
			seen[p] = true
			paths = append(paths, found{p, t})
		}
	}
	for _, t := range m.threads {
		if t.deleted || (req.GetThreadId() != "" && t.id != req.GetThreadId()) {
			continue
		}
		for _, p := range t.planPaths {
			add(p, t)
		}
		// threads recorded before plans were indexed still have them in their transcript
		for _, s := range m.threadSessionsLocked(t) {
			for _, e := range s.store.Entities() {
				if e.Type != devboxv1.EntityType_ENTITY_TYPE_TOOL_CALL {
					continue
				}
				for _, p := range plans.FromToolCall(m.opts.Home, e.Body) {
					add(p, t)
				}
			}
		}
		dir := filepath.Join(m.opts.Home, workspace.ThreadsDir, t.id)
		trees := make([]string, 0, len(t.worktrees))
		for _, repo := range t.worktrees {
			trees = append(trees, filepath.Join(dir, repo))
		}
		for _, p := range plans.Scan(plans.ThreadDirs(m.opts.Home, dir, trees)) {
			add(p, t)
		}
	}
	// read after the lock: describing a plan touches the disk
	type owner struct {
		id    string
		agent devboxv1.AgentType
	}
	owners := make([]owner, len(paths))
	for i, f := range paths {
		owners[i] = owner{f.thread.id, f.thread.agent}
	}
	m.mu.Unlock()

	resp := &devboxv1.ListPlansResponse{}
	for i, f := range paths {
		if doc, ok := plans.Describe(m.opts.Home, f.path, owners[i].id, owners[i].agent); ok {
			resp.Plans = append(resp.Plans, doc)
		}
	}
	plans.Sort(resp.Plans)
	return resp, nil
}

// threadSessionsLocked is a thread's session and every subagent session below it.
func (m *Manager) threadSessionsLocked(t *thread) []*session {
	var out []*session
	for _, s := range m.sessions {
		if s.store == nil {
			continue
		}
		if s.thread == t || m.rootThreadLocked(s) == t {
			out = append(out, s)
		}
	}
	return out
}

// rootThreadLocked is the thread a session, or the ancestor a subagent session hangs from, belongs to.
func (m *Manager) rootThreadLocked(s *session) *thread {
	for seen := 0; s != nil && seen <= len(m.sessions); seen++ {
		if s.thread != nil {
			return s.thread
		}
		s = m.sessions[s.parent]
	}
	return nil
}
