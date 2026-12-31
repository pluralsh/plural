package transcript

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/klauspost/compress/zstd"
	"google.golang.org/protobuf/encoding/protojson"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/statedb"
)

func entity(session, id string, pos, rev uint64) *devboxv1.AcpEntity {
	return &devboxv1.AcpEntity{
		Key:      &devboxv1.EntityKey{SessionId: session, Type: devboxv1.EntityType_ENTITY_TYPE_AGENT_MESSAGE, Id: id},
		Position: pos,
		Revision: rev,
		Settled:  true,
		AcpJson:  fmt.Appendf(nil, `{"id":%q,"rev":%d}`, id, rev),
	}
}

func newStore(t *testing.T) *Store {
	t.Helper()
	s := Memory()
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func positions(p *Page) []uint64 {
	out := make([]uint64, len(p.Entities))
	for i, e := range p.Entities {
		out[i] = e.GetPosition()
	}
	return out
}

func appendRange(t *testing.T, s *Store, session string, from, to uint64) {
	t.Helper()
	for i := from; i <= to; i++ {
		if err := s.Append(context.Background(), []*devboxv1.AcpEntity{entity(session, fmt.Sprint(i), i, 1)}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCopyRekeysToTheNewSession(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	if err := s.Append(ctx, []*devboxv1.AcpEntity{entity("s1", "a", 1, 2), entity("s1", "b", 3, 1), entity("other", "c", 9, 1)}); err != nil {
		t.Fatal(err)
	}
	last, err := s.Copy(ctx, "s1", "s2")
	if err != nil || last != 3 {
		t.Fatalf("Copy = %d, %v", last, err)
	}
	p, err := s.Timeline(ctx, "s2", 0, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := positions(p); fmt.Sprint(got) != "[1 3]" {
		t.Fatalf("copied positions = %v", got)
	}
	for _, e := range p.Entities {
		if e.GetKey().GetSessionId() != "s2" {
			t.Fatalf("copied entity keyed to %q", e.GetKey().GetSessionId())
		}
	}
	if p.Entities[0].GetRevision() != 2 {
		t.Fatalf("revision = %d", p.Entities[0].GetRevision())
	}
	if src, _ := s.Timeline(ctx, "s1", 0, 10, nil); len(src.Entities) != 2 {
		t.Fatalf("source after copy: %v", positions(src))
	}
	if last, err := s.Copy(ctx, "empty", "s3"); err != nil || last != 0 {
		t.Fatalf("Copy of an empty session = %d, %v", last, err)
	}
}

func TestAppendIsIdempotentOnRevision(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)

	if err := s.Append(ctx, []*devboxv1.AcpEntity{entity("s1", "a", 1, 1), entity("s1", "b", 2, 1)}); err != nil {
		t.Fatal(err)
	}
	// Replay of the same revisions plus a newer revision of "a" and an older one of "b".
	if err := s.Append(ctx, []*devboxv1.AcpEntity{entity("s1", "a", 1, 1), entity("s1", "a", 1, 3), entity("s1", "b", 2, 1)}); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(ctx, []*devboxv1.AcpEntity{entity("s1", "a", 1, 2)}); err != nil {
		t.Fatal(err)
	}

	page, err := s.Timeline(ctx, "s1", 0, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := positions(page); len(got) != 2 || got[0] != 1 || got[1] != 2 {
		t.Fatalf("positions = %v", got)
	}
	if page.Entities[0].GetRevision() != 3 {
		t.Fatalf("revision of a = %d, want 3", page.Entities[0].GetRevision())
	}
	if page.HasMore {
		t.Fatal("unexpected has_more")
	}
	if err := s.Append(ctx, []*devboxv1.AcpEntity{entity("", "x", 3, 1)}); err == nil {
		t.Fatal("entity without a session accepted")
	}
}

func TestTimelinePagesForward(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	appendRange(t, s, "s1", 1, 10)
	if err := s.Append(ctx, []*devboxv1.AcpEntity{entity("s1", "4", 4, 2), entity("s1", "11", 11, 1)}); err != nil {
		t.Fatal(err)
	}
	// An in-flight entity far past the first page must wait for the page it belongs to.
	overlay := []*devboxv1.AcpEntity{entity("s1", "12", 12, 1), entity("other", "x", 2, 9)}

	var all []uint64
	revs := map[uint64]uint64{}
	after := uint64(0)
	for range 20 {
		page, err := s.Timeline(ctx, "s1", after, 4, overlay)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range page.Entities {
			revs[e.GetPosition()] = e.GetRevision()
		}
		all = append(all, positions(page)...)
		after = page.NextPosition
		if !page.HasMore {
			break
		}
	}
	if fmt.Sprint(all) != "[1 2 3 4 5 6 7 8 9 10 11 12]" || revs[4] != 2 {
		t.Fatalf("paged forwards to %v (revision at 4 = %d)", all, revs[4])
	}
}

func TestTimelineBeforePagesNewestFirst(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	appendRange(t, s, "s1", 1, 10)
	if err := s.Append(ctx, []*devboxv1.AcpEntity{entity("s1", "4", 4, 2), entity("s1", "11", 11, 1)}); err != nil {
		t.Fatal(err)
	}
	overlay := []*devboxv1.AcpEntity{entity("s1", "12", 12, 1), entity("other", "x", 13, 1)}

	newest, err := s.TimelineBefore(ctx, "s1", 0, 4, overlay)
	if err != nil {
		t.Fatal(err)
	}
	if got := positions(newest); fmt.Sprint(got) != "[9 10 11 12]" || !newest.HasMore || newest.NextPosition != 9 {
		t.Fatalf("newest page = %v has_more=%v next=%d", got, newest.HasMore, newest.NextPosition)
	}

	var all []uint64
	revs := map[uint64]uint64{}
	before := uint64(0)
	for range 20 {
		page, err := s.TimelineBefore(ctx, "s1", before, 4, overlay)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range page.Entities {
			revs[e.GetPosition()] = e.GetRevision()
		}
		all = append(positions(page), all...)
		before = page.NextPosition
		if !page.HasMore {
			break
		}
	}
	if fmt.Sprint(all) != "[1 2 3 4 5 6 7 8 9 10 11 12]" || revs[4] != 2 {
		t.Fatalf("paged backwards to %v (revision at 4 = %d)", all, revs[4])
	}

	mid, err := s.TimelineBefore(ctx, "s1", 6, 2, nil)
	if err != nil || fmt.Sprint(positions(mid)) != "[4 5]" || !mid.HasMore {
		t.Fatalf("page before 6 = %v, %v", mid, err)
	}
	first, err := s.TimelineBefore(ctx, "s1", 1, 4, nil)
	if err != nil || len(first.Entities) != 0 || first.HasMore {
		t.Fatalf("page before 1 = %v, %v", first, err)
	}
	if last, err := s.LastPosition(ctx, "s1"); err != nil || last != 11 {
		t.Fatalf("last position = %d, %v", last, err)
	}
	if last, err := s.LastPosition(ctx, "none"); err != nil || last != 0 {
		t.Fatalf("last position of an empty session = %d, %v", last, err)
	}
}

func TestTimelineOverlay(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	if err := s.Append(ctx, []*devboxv1.AcpEntity{entity("s1", "a", 1, 1)}); err != nil {
		t.Fatal(err)
	}
	inflight := entity("s1", "b", 2, 1)
	inflight.Settled = false
	page, err := s.Timeline(ctx, "s1", 0, 10, []*devboxv1.AcpEntity{inflight, entity("other", "x", 1, 9)})
	if err != nil {
		t.Fatal(err)
	}
	if got := positions(page); len(got) != 2 || page.Entities[1].GetSettled() {
		t.Fatalf("overlay not merged: %v", got)
	}
}

func TestOnDiskStoreSurvivesReopenAndResets(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	db, err := statedb.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, db, "")
	if err != nil {
		t.Fatal(err)
	}
	const child = "s1/subagent/task-1"
	appendRange(t, s, "s1", 1, 3)
	appendRange(t, s, child, 1, 3)
	_ = db.Close()

	if db, err = statedb.Open(path); err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck
	if s, err = Open(ctx, db, ""); err != nil {
		t.Fatal(err)
	}
	for _, sess := range []string{"s1", child} {
		page, err := s.Timeline(ctx, sess, 0, 10, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Entities) != 3 {
			t.Fatalf("%s after reopen: %v", sess, positions(page))
		}
	}

	if err := s.Reset(ctx); err != nil {
		t.Fatal(err)
	}
	page, err := s.Timeline(ctx, "s1", 0, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Entities) != 0 {
		t.Fatalf("entities left after reset: %v", positions(page))
	}
}

func writeLegacy(t *testing.T, path string, entities ...*devboxv1.AcpEntity) {
	t.Helper()
	var buf bytes.Buffer
	for _, e := range entities {
		line, err := protojson.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		buf.Write(line)
		buf.WriteByte('\n')
	}
	enc, _ := zstd.NewWriter(nil)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, enc.EncodeAll(buf.Bytes(), nil), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestOpenImportsTheFileStore(t *testing.T) {
	ctx := context.Background()
	legacy := filepath.Join(t.TempDir(), "transcripts")
	session := filepath.Join(legacy, "sessions", "czE")
	writeLegacy(t, filepath.Join(session, "snapshot", "g00000000000000000001", "000000.ndjson.zst"),
		entity("s1", "1", 1, 1), entity("s1", "2", 2, 1))
	// A segment newer than the snapshot, with a later revision of one of its entities.
	writeLegacy(t, filepath.Join(session, "segments", "00000000000000000001-0-ab.ndjson.zst"),
		entity("s1", "2", 2, 4), entity("s1", "3", 3, 1))
	if err := os.WriteFile(filepath.Join(session, "segments", "torn.ndjson.zst"), []byte("torn"), 0o600); err != nil {
		t.Fatal(err)
	}

	db, err := statedb.Memory()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() //nolint:errcheck
	s, err := Open(ctx, db, legacy)
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.Timeline(ctx, "s1", 0, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(positions(page)) != "[1 2 3]" || page.Entities[1].GetRevision() != 4 {
		t.Fatalf("imported %v (revision at 2 = %d)", positions(page), page.Entities[1].GetRevision())
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("file store left behind: %v", err)
	}
}

// Tool results carry screenshots whole, so a page of a few could pass a gRPC hop's message limit: past PageBudget
// a page ends early, either way, and says there's more.
func TestTimelinePagesStayWithinTheBudget(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)
	big := func(pos uint64) *devboxv1.AcpEntity {
		e := entity("s1", fmt.Sprint(pos), pos, 1)
		e.AcpJson = bytes.Repeat([]byte("x"), PageBudget/2+1)
		return e
	}
	for pos := uint64(1); pos <= 5; pos++ {
		if err := s.Append(ctx, []*devboxv1.AcpEntity{big(pos)}); err != nil {
			t.Fatal(err)
		}
	}

	fwd, err := s.Timeline(ctx, "s1", 0, 200, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := positions(fwd); fmt.Sprint(got) != "[1]" || !fwd.HasMore || fwd.NextPosition != 1 {
		t.Fatalf("forward page %v, more %v, next %d", got, fwd.HasMore, fwd.NextPosition)
	}

	back, err := s.TimelineBefore(ctx, "s1", 0, 200, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := positions(back); fmt.Sprint(got) != "[5]" || !back.HasMore || back.NextPosition != 5 {
		t.Fatalf("newest page %v, more %v, next %d", got, back.HasMore, back.NextPosition)
	}

	// paging on reads every entity, one over-budget page at a time
	var seen []uint64
	for after := uint64(0); ; {
		p, err := s.Timeline(ctx, "s1", after, 200, nil)
		if err != nil {
			t.Fatal(err)
		}
		seen = append(seen, positions(p)...)
		if !p.HasMore {
			break
		}
		after = p.NextPosition
	}
	if fmt.Sprint(seen) != "[1 2 3 4 5]" {
		t.Fatalf("paged %v", seen)
	}
}
