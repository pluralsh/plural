// Package transcript is the box's durable transcript: the latest settled revision of every entity, kept in the
// daemon's state database so it survives suspends, snapshots and daemon restarts, and served to the gateway by
// Daemon.GetTimeline.
//
// One row per entity, keyed by (session, type, id), holds its highest revision: writes are idempotent and a lower
// revision never replaces a higher one. Pages are range scans of the (session, position) index.
package transcript

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"

	"google.golang.org/protobuf/proto"
	"zombiezen.com/go/sqlite"
	"zombiezen.com/go/sqlite/sqlitex"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/statedb"
)

const defaultLimit = 200

// The transcript_entities table is created by statedb's migrations.
const upsertEntity = `
INSERT INTO transcript_entities (session, type, id, position, revision, entity) VALUES (?, ?, ?, ?, ?, ?)
ON CONFLICT (session, type, id) DO UPDATE SET position = excluded.position, revision = excluded.revision, entity = excluded.entity
WHERE excluded.revision > transcript_entities.revision`

// Store is a box's transcript.
type Store struct {
	db    *statedb.DB
	owned bool
}

// Open returns the transcript in db, first importing the transcript left in legacyDir by the file store this one
// replaced, if any.
func Open(ctx context.Context, db *statedb.DB, legacyDir string) (*Store, error) {
	s := &Store{db: db}
	if legacyDir != "" {
		if err := s.importLegacy(ctx, legacyDir); err != nil {
			return nil, fmt.Errorf("importing %s: %w", legacyDir, err)
		}
	}
	return s, nil
}

// Memory returns a transcript in its own in-memory database (tests).
func Memory() *Store {
	db, err := statedb.Memory()
	if err == nil {
		var s *Store
		if s, err = Open(context.Background(), db, ""); err == nil {
			s.owned = true
			return s
		}
	}
	panic(fmt.Sprintf("in-memory transcript: %v", err))
}

// Close closes the database if the store opened it (Memory); the daemon closes its own.
func (s *Store) Close() error {
	if s.owned {
		return s.db.Close()
	}
	return nil
}

// ---- entities ----

type entityKey struct {
	typ devboxv1.EntityType
	id  string
}

func keyOf(e *devboxv1.AcpEntity) entityKey {
	return entityKey{typ: e.GetKey().GetType(), id: e.GetKey().GetId()}
}

// mergeInto keeps the highest revision per entity; ties keep the one already there.
func mergeInto(m map[entityKey]*devboxv1.AcpEntity, entities ...*devboxv1.AcpEntity) {
	for _, e := range entities {
		k := keyOf(e)
		if prev := m[k]; prev == nil || e.GetRevision() > prev.GetRevision() {
			m[k] = e
		}
	}
}

func sortByPosition(entities []*devboxv1.AcpEntity) {
	sort.SliceStable(entities, func(i, j int) bool {
		if entities[i].GetPosition() != entities[j].GetPosition() {
			return entities[i].GetPosition() < entities[j].GetPosition()
		}
		ki, kj := keyOf(entities[i]), keyOf(entities[j])
		if ki.typ != kj.typ {
			return ki.typ < kj.typ
		}
		return ki.id < kj.id
	})
}

// Append durably writes entity revisions in one transaction. Entities without a session are rejected.
func (s *Store) Append(ctx context.Context, entities []*devboxv1.AcpEntity) error {
	for _, e := range entities {
		if e.GetKey().GetSessionId() == "" {
			return fmt.Errorf("entity %s/%s: empty session id", e.GetKey().GetType(), e.GetKey().GetId())
		}
	}
	return s.db.Write(ctx, func(conn *sqlite.Conn) error {
		for _, e := range entities {
			data, err := proto.Marshal(e)
			if err != nil {
				return err
			}
			k := e.GetKey()
			if err := sqlitex.Execute(conn, upsertEntity, &sqlitex.ExecOptions{
				Args: []any{k.GetSessionId(), int64(k.GetType()), k.GetId(), dbPosition(e.GetPosition()), dbPosition(e.GetRevision()), data},
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

// dbPosition clamps a position or revision into SQLite's signed integers.
func dbPosition(p uint64) int64 { return int64(min(p, math.MaxInt64)) }

func (s *Store) query(ctx context.Context, query string, args ...any) ([]*devboxv1.AcpEntity, error) {
	var out []*devboxv1.AcpEntity
	err := s.db.Read(ctx, func(conn *sqlite.Conn) error {
		return sqlitex.Execute(conn, query, &sqlitex.ExecOptions{
			Args: args,
			ResultFunc: func(stmt *sqlite.Stmt) error {
				buf := make([]byte, stmt.ColumnLen(0))
				stmt.ColumnBytes(0, buf)
				e := &devboxv1.AcpEntity{}
				if err := proto.Unmarshal(buf, e); err != nil {
					return err
				}
				out = append(out, e)
				return nil
			},
		})
	})
	return out, err
}

// ---- timeline ----

// Page is one page of a session's timeline, in position order.
type Page struct {
	Entities     []*devboxv1.AcpEntity
	NextPosition uint64
	HasMore      bool
}

func overlayFor(session string, overlay []*devboxv1.AcpEntity) []*devboxv1.AcpEntity {
	var out []*devboxv1.AcpEntity
	for _, e := range overlay {
		if e.GetKey().GetSessionId() == session {
			out = append(out, e)
		}
	}
	return out
}

// Timeline returns up to limit entities with position > after, merged with overlay (revisions the caller holds in
// memory; they win when their revision is higher).
func (s *Store) Timeline(ctx context.Context, session string, after uint64, limit int, overlay []*devboxv1.AcpEntity) (*Page, error) {
	if session == "" {
		return nil, errors.New("empty session id")
	}
	if limit <= 0 {
		limit = defaultLimit
	}
	own := overlayFor(session, overlay)
	// Overlay entities replace or add to stored ones, so a page needs at most limit+1 stored rows past the overlay.
	fetch := limit + 1 + len(own)
	stored, err := s.query(ctx, `SELECT entity FROM transcript_entities WHERE session = ? AND position > ?
		ORDER BY position, type, id LIMIT ?`, session, dbPosition(after), fetch)
	if err != nil {
		return nil, err
	}
	// Past the last stored row read, an overlay entity could sort after rows that weren't.
	boundary := uint64(math.MaxUint64)
	if len(stored) == fetch {
		boundary = stored[len(stored)-1].GetPosition()
	}
	merged := map[entityKey]*devboxv1.AcpEntity{}
	mergeInto(merged, stored...)
	mergeInto(merged, own...)
	out := make([]*devboxv1.AcpEntity, 0, len(merged))
	for _, e := range merged {
		if e.GetPosition() > after && e.GetPosition() <= boundary {
			out = append(out, e)
		}
	}
	sortByPosition(out)
	page := &Page{NextPosition: after}
	if len(out) > limit {
		out = out[:limit]
		page.HasMore = true
	}
	if n := withinBudget(out, false); n < len(out) {
		out = out[:n]
		page.HasMore = true
	}
	page.Entities = out
	if len(out) > 0 {
		page.NextPosition = out[len(out)-1].GetPosition()
	}
	return page, nil
}

// TimelineBefore returns the newest limit entities with position < before (0: the newest of all), in position
// order. HasMore says older entities exist and NextPosition is the cursor for them.
func (s *Store) TimelineBefore(ctx context.Context, session string, before uint64, limit int, overlay []*devboxv1.AcpEntity) (*Page, error) {
	if session == "" {
		return nil, errors.New("empty session id")
	}
	if limit <= 0 {
		limit = defaultLimit
	}
	if before == 0 {
		before = math.MaxUint64
	}
	own := overlayFor(session, overlay)
	fetch := limit + 1 + len(own)
	stored, err := s.query(ctx, `SELECT entity FROM transcript_entities WHERE session = ? AND position < ?
		ORDER BY position DESC, type DESC, id DESC LIMIT ?`, session, dbPosition(before), fetch)
	if err != nil {
		return nil, err
	}
	floor := uint64(0)
	if len(stored) == fetch {
		floor = stored[len(stored)-1].GetPosition()
	}
	merged := map[entityKey]*devboxv1.AcpEntity{}
	mergeInto(merged, stored...)
	mergeInto(merged, own...)
	out := make([]*devboxv1.AcpEntity, 0, len(merged))
	for _, e := range merged {
		if e.GetPosition() < before && e.GetPosition() >= floor {
			out = append(out, e)
		}
	}
	sortByPosition(out)
	page := &Page{NextPosition: before}
	if len(out) > limit {
		out = out[len(out)-limit:]
		page.HasMore = true
	}
	if n := withinBudget(out, true); n < len(out) {
		out = out[len(out)-n:]
		page.HasMore = true
	}
	page.Entities = out
	if len(out) > 0 {
		page.NextPosition = out[0].GetPosition()
	}
	return page, nil
}

// PageBudget bounds a timeline page's encoded size. Entities carry tool output whole, a browser screenshot's
// base64 image among it, so a page of a few could pass the gRPC message limit of a hop between console and the box
// (grpc-go's 4 MiB default, unless raised) and fail the transcript outright; past the budget a page ends early and
// HasMore says to fetch the rest.
const PageBudget = 3 << 20

// withinBudget is how many of entities fit PageBudget, counted from the newest end when fromEnd. The first always
// fits, so paging advances past an entity that alone is over budget.
func withinBudget(entities []*devboxv1.AcpEntity, fromEnd bool) int {
	total := 0
	for i := range entities {
		e := entities[i]
		if fromEnd {
			e = entities[len(entities)-1-i]
		}
		total += proto.Size(e)
		if total > PageBudget && i > 0 {
			return i
		}
	}
	return len(entities)
}

// LastPosition is the highest position stored for a session, 0 when it has none.
func (s *Store) LastPosition(ctx context.Context, session string) (uint64, error) {
	var last int64
	err := s.db.Read(ctx, func(conn *sqlite.Conn) error {
		return sqlitex.Execute(conn, `SELECT MAX(position) FROM transcript_entities WHERE session = ?`, &sqlitex.ExecOptions{
			Args:       []any{session},
			ResultFunc: func(stmt *sqlite.Stmt) error { last = stmt.ColumnInt64(0); return nil },
		})
	})
	return uint64(max(last, 0)), err
}

// Copy gives session to every entity of session from, keeping positions and revisions, and returns the highest
// position copied (0 when from has none). A forked session starts with its parent's history this way.
func (s *Store) Copy(ctx context.Context, from, to string) (uint64, error) {
	if from == "" || to == "" {
		return 0, errors.New("empty session id")
	}
	var last uint64
	err := s.db.Write(ctx, func(conn *sqlite.Conn) error {
		var entities []*devboxv1.AcpEntity
		err := sqlitex.Execute(conn, `SELECT entity FROM transcript_entities WHERE session = ?`, &sqlitex.ExecOptions{
			Args: []any{from},
			ResultFunc: func(stmt *sqlite.Stmt) error {
				buf := make([]byte, stmt.ColumnLen(0))
				stmt.ColumnBytes(0, buf)
				e := &devboxv1.AcpEntity{}
				if err := proto.Unmarshal(buf, e); err != nil {
					return err
				}
				entities = append(entities, e)
				return nil
			},
		})
		if err != nil {
			return err
		}
		for _, e := range entities {
			e.Key.SessionId = to
			data, err := proto.Marshal(e)
			if err != nil {
				return err
			}
			if err := sqlitex.Execute(conn, upsertEntity, &sqlitex.ExecOptions{
				Args: []any{to, int64(e.GetKey().GetType()), e.GetKey().GetId(), dbPosition(e.GetPosition()), dbPosition(e.GetRevision()), data},
			}); err != nil {
				return err
			}
			last = max(last, e.GetPosition())
		}
		return nil
	})
	return last, err
}

// Reset deletes the whole transcript (a snapshot restored as a new instance starts with an empty history).
func (s *Store) Reset(ctx context.Context) error {
	return s.db.Write(ctx, func(conn *sqlite.Conn) error {
		return sqlitex.Execute(conn, `DELETE FROM transcript_entities`, nil)
	})
}
