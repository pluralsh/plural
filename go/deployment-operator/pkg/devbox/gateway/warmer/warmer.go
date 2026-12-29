// Package warmer boots a throwaway actor of each devbox template on nodes that join after the gateway started, so
// the node pulls and unpacks the template's image (about 25s for a devbox image) before an instance resumes there.
//
// Substrate can't place an actor on a given node: it samples two eligible workers and takes the less loaded one.
// A new node's worker is empty, so it wins whenever it's sampled, and the warmer boots up to Attempts actors per
// cold node until one lands there. Actors run one at a time and are deleted once running, or on the next pass if
// that delete fails, so warming holds at most one worker slot; worker autoscaling doesn't count them
// (substrate.IsWarmActor).
//
// Warming must never make an instance wait, and a warm actor holding a slot makes Substrate turn an instance's
// resume away. The pool is no bigger than the running instances plus a few spare slots, often one, so:
//   - a warm actor boots only where it leaves a slot free (reservedSlots), checked before each boot, since warming
//     every revision in use takes minutes. Where the only free slot is the spare one, nodes stay cold;
//   - none boots while an instance is resuming (Deps.Busy);
//   - one already booting is stopped and deleted once an instance is turned away for lack of room (Deps.Preempt),
//     which happens when several instances resume at once.
package warmer

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/apimachinery/pkg/labels"

	"github.com/pluralsh/console/go/deployment-operator/api/v1alpha1"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/gateway/actors"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/gateway/core"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/gateway/homes"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/substrate"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/substrate/ateapi"
)

const (
	defaultInterval       = 20 * time.Second
	defaultAttempts       = 3
	defaultAttemptTimeout = 3 * time.Minute
	cleanupTimeout        = 30 * time.Second
	defaultStartRetry     = time.Second
	// listTimeout bounds each pass's worker list: a Substrate that takes the call but never answers would otherwise
	// stall warming.
	listTimeout = 30 * time.Second
	// reservedSlots is how many free slots a warm actor leaves for instances where it boots.
	reservedSlots = 1
	// preemptPoll is how often a booting warm actor checks whether an instance needs its slot, and deleteRetry how
	// soon its delete is tried again while the resume it stopped still holds the actor.
	preemptPoll = 100 * time.Millisecond
	deleteRetry = 250 * time.Millisecond
)

// errPreempted ends a warm boot whose slot an instance needs.
var errPreempted = errors.New("an instance needs the slot")

// Actors is the Substrate subset the warmer uses (*actors.Client).
type Actors interface {
	ListWorkers(ctx context.Context) ([]*ateapi.Worker, error)
	ListActors(ctx context.Context, atespace string) ([]*ateapi.Actor, error)
	GetActorTemplate(ctx context.Context, ref actors.Ref) (*ateapi.ActorTemplate, error)
	CreateActor(ctx context.Context, spec actors.Spec) (*ateapi.Actor, error)
	GetActor(ctx context.Context, ref actors.Ref) (*ateapi.Actor, error)
	Resume(ctx context.Context, ref actors.Ref) error
	WaitState(ctx context.Context, ref actors.Ref, states ...ateapi.ActorState) (*ateapi.Actor, error)
	DeleteActor(ctx context.Context, ref actors.Ref) error
}

// Runners lists DevboxRunners (*core.KubeRunners).
type Runners interface {
	List(ctx context.Context) ([]*core.Runner, error)
}

type Config struct {
	Interval time.Duration
	// Attempts is how many warm actors a cold node gets to land one before the warmer gives up on it.
	Attempts       int
	AttemptTimeout time.Duration
	// StartRetry is the first wait before the first pass is tried again when Substrate isn't answering yet. It
	// doubles up to Interval.
	StartRetry time.Duration
}

type Deps struct {
	Actors  Actors
	Runners Runners
	// Homes are the home drivers by storage, which seed warm actors' homes as they seed instances'.
	Homes map[v1alpha1.DevboxHomeStorage]homes.Driver
	Log   logr.Logger
	Now   func() time.Time
	// Busy, when set, reports that an instance is resuming: the warmer then boots nothing until it's done.
	Busy func() bool
	// Preempt, when set, reports that an instance is waiting for a worker with room: the warmer then stops the warm
	// actor it is booting, to free its slot.
	Preempt func() bool
}

type Warmer struct {
	cfg  Config
	deps Deps

	// templates is keyed "<atespace>/<template>".
	templates map[string]*template
	seeded    bool
	seq       int
}

type template struct {
	selector labels.Selector
	limits   *ateapi.Resources
	// warm holds the nodes the template was warmed on, already ran on, existed on before the warmer started, or
	// was given up on.
	warm map[string]bool
	// tries counts the warm actors booted while a node was cold.
	tries map[string]int
}

func New(cfg Config, deps Deps) *Warmer {
	if cfg.Interval == 0 {
		cfg.Interval = defaultInterval
	}
	if cfg.Attempts == 0 {
		cfg.Attempts = defaultAttempts
	}
	if cfg.AttemptTimeout == 0 {
		cfg.AttemptTimeout = defaultAttemptTimeout
	}
	if cfg.StartRetry == 0 {
		cfg.StartRetry = defaultStartRetry
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	return &Warmer{cfg: cfg, deps: deps, templates: map[string]*template{}}
}

// Run warms new nodes until ctx is done.
func (w *Warmer) Run(ctx context.Context) error {
	t := time.NewTicker(w.cfg.Interval)
	defer t.Stop()
	denied, starting := false, false
	retry := w.cfg.StartRetry
	for {
		err := w.pass(ctx)
		switch c := status.Code(err); {
		case err != nil && ctx.Err() == nil && !w.seeded && (actors.Retryable(err) || c == codes.DeadlineExceeded):
			// Substrate's API isn't up yet, as after every device start: try again soon rather than a full interval
			// later, so the first pass records the nodes as soon as it can.
			if !starting {
				w.deps.Log.Info("Substrate isn't answering yet; node warming starts once it does", "error", err.Error())
				starting = true
			}
			if !sleep(ctx, retry) {
				return nil
			}
			retry = min(2*retry, w.cfg.Interval)
			continue
		case c == codes.Unimplemented:
			w.deps.Log.Info("can't list Substrate workers; node warming disabled", "error", err.Error())
			return nil
		case c == codes.PermissionDenied:
			// The operator grants the gateway global viewer (which listing workers needs) after it deploys the
			// gateway, so a fresh install is denied until the DevboxRunner reconciles its atespace. Keep retrying.
			if !denied {
				w.deps.Log.Info("can't list Substrate workers yet; node warming waits for the gateway's global viewer grant", "error", err.Error())
				denied = true
			}
		case err != nil && ctx.Err() == nil:
			w.deps.Log.Info("node warming pass failed", "error", err.Error())
		case err == nil && denied:
			w.deps.Log.Info("can list Substrate workers; node warming enabled")
			denied = false
		}
		if err == nil && starting {
			w.deps.Log.Info("Substrate answers; node warming started")
			starting = false
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

// sleep waits d, reporting false when ctx ended first.
func sleep(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// revision is a runner revision to warm.
type revision struct {
	runner, template, goldenTag string
	home                        core.Home
}

// pass warms, on the nodes they haven't been on, every ready runner's current template and the older revisions
// its instances still run: an instance keeps its revision until it's recreated, so after an image bump a resume on
// a new node would otherwise unpack the old image cold. The first pass only records the nodes that already exist.
// Every pass first deletes the warm actors left behind, by a previous gateway or by a delete that failed.
func (w *Warmer) pass(ctx context.Context) error {
	listCtx, cancel := context.WithTimeout(ctx, listTimeout)
	workers, err := w.deps.Actors.ListWorkers(listCtx)
	cancel()
	if err != nil {
		return fmt.Errorf("listing workers: %w", err)
	}
	runners, err := w.deps.Runners.List(ctx)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	listed := map[string][]*ateapi.Actor{}
	for _, r := range runners {
		if r.Atespace == "" || r.Template == "" || r.GoldenTag == "" {
			continue
		}
		list, ok := listed[r.Atespace]
		if !ok {
			list = w.sweep(ctx, r.Atespace)
			listed[r.Atespace] = list
		}
		for _, rev := range revisionsToWarm(r, list) {
			key := r.Atespace + "/" + rev.template
			tmpl, err := w.template(ctx, key, r.Atespace, rev.template)
			if err != nil {
				w.deps.Log.Info("can't read the template to warm", "runner", r.Name, "template", rev.template, "error", err.Error())
				continue
			}
			seen[key] = true
			nodes := tmpl.nodesWithRoom(workers)
			if !w.seeded {
				for n := range nodes {
					tmpl.warm[n] = true
				}
				continue
			}
			cold := map[string]bool{}
			for n := range nodes {
				if !tmpl.warm[n] {
					cold[n] = true
				}
			}
			if len(cold) > 0 && !w.busy() {
				w.warmRevision(ctx, r, rev, tmpl, cold, list)
			}
		}
	}
	for key := range w.templates {
		if !seen[key] {
			delete(w.templates, key)
		}
	}
	w.seeded = true
	return ctx.Err()
}

// revisionsToWarm are r's current revision, which every new instance starts from, then the older ones that actors in
// list (its atespace's instances) run, most used first.
func revisionsToWarm(r *core.Runner, list []*ateapi.Actor) []revision {
	byTemplate := map[string]revision{}
	for _, rev := range r.Revisions {
		if rev.Template != "" && rev.GoldenTag != "" {
			byTemplate[rev.Template] = revision{runner: r.Name, template: rev.Template, goldenTag: rev.GoldenTag, home: rev.Home}
		}
	}
	byTemplate[r.Template] = revision{runner: r.Name, template: r.Template, goldenTag: r.GoldenTag, home: r.Home}

	uses := map[string]int{}
	for _, a := range list {
		if t := a.GetActorTemplate().GetName(); t != "" {
			if _, ok := byTemplate[t]; ok {
				uses[t]++
			}
		}
	}
	delete(uses, r.Template)
	out := make([]revision, 0, len(uses))
	for t := range uses {
		out = append(out, byTemplate[t])
	}
	slices.SortFunc(out, func(a, b revision) int {
		if d := uses[b.template] - uses[a.template]; d != 0 {
			return d
		}
		return strings.Compare(a.template, b.template)
	})
	return append([]revision{byTemplate[r.Template]}, out...)
}

func (w *Warmer) template(ctx context.Context, key, atespace, name string) (*template, error) {
	if t, ok := w.templates[key]; ok {
		return t, nil
	}
	at, err := w.deps.Actors.GetActorTemplate(ctx, actors.Ref{Atespace: atespace, Name: name})
	if err != nil {
		return nil, err
	}
	t := &template{
		selector: labels.SelectorFromSet(at.GetWorkerSelector().GetMatchLabels()),
		limits:   at.GetResources().GetLimits(),
		warm:     map[string]bool{},
		tries:    map[string]int{},
	}
	w.templates[key] = t
	return t, nil
}

// freeSlots is how many of the template's actors fit on wk now: none unless it's an active worker the template
// selects. It approximates Substrate's admission check, without the runtime's per-actor memory overhead: the operator
// sizes an instance's CPU as an equal share of the worker, so CPU bounds the count.
func (t *template) freeSlots(wk *ateapi.Worker) int64 {
	st := wk.GetStatus()
	if st.GetState() != ateapi.WorkerState_WORKER_STATE_ACTIVE || st.GetRegisteredEpoch() == 0 || wk.GetNodeName() == "" {
		return 0
	}
	if !t.selector.Matches(labels.Set(wk.GetLabels())) {
		return 0
	}
	capacity, used := st.GetCapacity(), st.GetAllocated()
	free := int64(capacity.GetActors() - used.GetActors())
	if c, l := capacity.GetCpuMillicores(), t.limits.GetCpuMillicores(); c > 0 && l > 0 {
		free = min(free, (c-used.GetCpuMillicores())/l)
	}
	if m, l := capacity.GetMemoryBytes(), t.limits.GetMemoryBytes(); m > 0 && l > 0 {
		free = min(free, (m-used.GetMemoryBytes())/l)
	}
	return max(free, 0)
}

// nodesWithRoom are the nodes with an active worker that could take one of the template's actors now.
func (t *template) nodesWithRoom(workers []*ateapi.Worker) map[string]bool {
	nodes := map[string]bool{}
	for _, wk := range workers {
		if t.freeSlots(wk) > 0 {
			nodes[wk.GetNodeName()] = true
		}
	}
	return nodes
}

func poolOf(wk *ateapi.Worker) string { return wk.GetWorkerNamespace() + "/" + wk.GetWorkerPool() }

// target picks where to boot the next warm actor: the zone to pin it to (empty for any worker) and the cold nodes it
// could land on there. It returns no nodes when every cold node is full or a warm actor would take a reserved slot.
// An instance's home ties it to its zone, so slots are reserved per zone. An unpinned actor lands in any pool with
// room, so each of those must keep its reserve.
func (t *template) target(workers []*ateapi.Worker, zonePools map[string]string, cold map[string]bool) (string, []string) {
	byPool, byZone := map[string]int64{}, map[string]int64{}
	for _, wk := range workers {
		free := t.freeSlots(wk)
		byPool[poolOf(wk)] += free
		if zone := zonePools[poolOf(wk)]; zone != "" {
			byZone[zone] += free
		}
	}
	spare := func(zone string) bool {
		if zone != "" {
			return byZone[zone] > reservedSlots
		}
		for _, free := range byPool {
			if free > 0 && free <= reservedSlots {
				return false
			}
		}
		return true
	}
	nodes := map[string]map[string]bool{}
	for _, wk := range workers {
		if zone := zonePools[poolOf(wk)]; cold[wk.GetNodeName()] && t.freeSlots(wk) > 0 && spare(zone) {
			if nodes[zone] == nil {
				nodes[zone] = map[string]bool{}
			}
			nodes[zone][wk.GetNodeName()] = true
		}
	}
	if len(nodes) == 0 {
		return "", nil
	}
	zone := slices.Min(slices.Collect(maps.Keys(nodes)))
	return zone, sorted(nodes[zone])
}

// warmRevision boots warm actors of rev's template until each cold node hosted one or ran out of attempts, or
// instances need the room. list is the atespace's actors.
func (w *Warmer) warmRevision(ctx context.Context, r *core.Runner, rev revision, tmpl *template, cold map[string]bool, list []*ateapi.Actor) {
	log := w.deps.Log.WithValues("runner", rev.runner, "template", rev.template)
	for _, a := range list {
		if a.GetStatus().GetState() == ateapi.ActorState_ACTOR_STATE_RUNNING && a.GetActorTemplate().GetName() == rev.template {
			node := a.GetStatus().GetWorkerAssignment().GetNodeName()
			tmpl.warm[node] = true
			delete(cold, node)
		}
	}

	for len(cold) > 0 && ctx.Err() == nil && !w.busy() {
		// Instances come and go while a pass warms revision after revision, so room is read again for every boot.
		listCtx, cancel := context.WithTimeout(ctx, listTimeout)
		workers, err := w.deps.Actors.ListWorkers(listCtx)
		cancel()
		if err != nil {
			log.Info("can't list workers to warm; retrying next pass", "error", err.Error())
			return
		}
		zone, nodes := tmpl.target(workers, r.ZonePools, cold)
		if len(nodes) == 0 || w.busy() {
			return
		}
		node, err := w.boot(ctx, rev, r.Atespace, zone)
		if errors.Is(err, errPreempted) {
			log.Info("stopped a warm actor to make room for an instance; retrying next pass", "nodes", nodes)
			return
		}
		for _, n := range nodes {
			tmpl.tries[n]++
		}
		if err != nil {
			log.Info("warm actor failed; retrying next pass", "nodes", nodes, "error", err.Error())
			return
		}
		tmpl.warm[node] = true
		if cold[node] {
			delete(cold, node)
			delete(tmpl.tries, node)
			log.Info("warmed node", "node", node)
		}
		for n := range cold {
			if tmpl.tries[n] >= w.cfg.Attempts {
				log.Info("no warm actor landed on node; giving up", "node", n, "attempts", tmpl.tries[n])
				tmpl.warm[n] = true
				delete(tmpl.tries, n)
				delete(cold, n)
			}
		}
	}
}

// boot runs one warm actor of rev's template from its golden tag, in zone unless it's empty, and returns the node it
// ran on, or errPreempted when an instance needed its slot first. The actor has no egress policy, so it can't reach
// anything, and is always deleted.
func (w *Warmer) boot(ctx context.Context, rev revision, atespace, zone string) (string, error) {
	w.seq++
	ref := actors.Ref{Atespace: atespace, Name: fmt.Sprintf("%s%x-%d", substrate.WarmActorPrefix, w.deps.Now().Unix(), w.seq)}
	ctx, cancel := context.WithTimeout(ctx, w.cfg.AttemptTimeout)
	defer cancel()
	defer func() {
		cctx, ccancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer ccancel()
		if err := w.delete(cctx, ref); err != nil {
			w.deps.Log.Info("could not delete the warm actor", "actor", ref.String(), "error", err.Error())
		}
	}()

	spec := actors.Spec{Ref: ref, Template: rev.template, SourceTag: rev.goldenTag, Zone: zone}
	if rev.home.Storage.External() {
		spec.SourceTag, spec.Preview = "", true
	}
	// The golden memory snapshot expects the revision's golden home, which the driver seeds as for an instance.
	driver := w.deps.Homes[rev.home.Storage]
	if rev.home.Seed != "" && driver == nil {
		return "", fmt.Errorf("the gateway has no %s controller address to seed the home of warm actor %s", rev.home.Storage, ref)
	}
	actor, err := w.deps.Actors.CreateActor(ctx, spec)
	if err != nil {
		return "", fmt.Errorf("creating warm actor %s: %w", ref, err)
	}
	// Only the resume takes a slot, so only it is preempted: stopping the seeding before it could leak the home.
	slotCtx, release := w.preemptible(ctx)
	defer release()
	resume := func() error { return w.deps.Actors.Resume(slotCtx, ref) }
	if rev.home.Seed != "" {
		err = homes.Start(ctx, driver, w.deps.Actors, actor, rev.home.Seed, rev.home.Bytes, resume)
	} else {
		err = resume()
	}
	if preempted(slotCtx) {
		return "", errPreempted
	}
	if err != nil {
		return "", fmt.Errorf("resuming warm actor %s: %w", ref, err)
	}
	a, err := w.deps.Actors.WaitState(slotCtx, ref, ateapi.ActorState_ACTOR_STATE_RUNNING)
	if preempted(slotCtx) {
		return "", errPreempted
	}
	if err != nil {
		return "", fmt.Errorf("waiting for warm actor %s: %w", ref, err)
	}
	node := a.GetStatus().GetWorkerAssignment().GetNodeName()
	if node == "" {
		return "", errors.New("the running warm actor reports no node")
	}
	return node, nil
}

// preemptible returns a context that ends with errPreempted once an instance is waiting for room. Substrate runs a
// resume on its caller's context, so ending it stops the restore. release must be called.
func (w *Warmer) preemptible(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(ctx)
	if w.deps.Preempt != nil {
		go func() {
			for sleep(ctx, preemptPoll) {
				if w.deps.Preempt() {
					cancel(errPreempted)
					return
				}
			}
		}()
	}
	return ctx, func() { cancel(nil) }
}

func preempted(ctx context.Context) bool { return errors.Is(context.Cause(ctx), errPreempted) }

// delete deletes a warm actor, trying again until ctx ends while Substrate is still unwinding the resume it stopped,
// which holds the actor's lease: the slot is only free once the actor is gone.
func (w *Warmer) delete(ctx context.Context, ref actors.Ref) error {
	for {
		err := w.deps.Actors.DeleteActor(ctx, ref)
		if status.Code(err) != codes.Aborted || !sleep(ctx, deleteRetry) {
			return err
		}
	}
}

// sweep deletes the warm actors in atespace and returns its other actors. Warm actors boot one at a time within a
// pass, so any it finds were left behind: by a gateway that stopped mid-boot, or by a delete that failed, as it
// does while a new node's atelet is still starting.
func (w *Warmer) sweep(ctx context.Context, atespace string) []*ateapi.Actor {
	list, err := w.deps.Actors.ListActors(ctx, atespace)
	if err != nil {
		w.deps.Log.Info("can't list actors to remove stale warm actors", "atespace", atespace, "error", err.Error())
		return nil
	}
	var rest []*ateapi.Actor
	for _, a := range list {
		name := a.GetMetadata().GetName()
		if !substrate.IsWarmActor(name) {
			rest = append(rest, a)
			continue
		}
		ref := actors.Ref{Atespace: atespace, Name: name}
		if err := w.deps.Actors.DeleteActor(ctx, ref); err != nil {
			w.deps.Log.Info("could not delete a stale warm actor", "actor", ref.String(), "error", err.Error())
		}
	}
	return rest
}

func (w *Warmer) busy() bool {
	return w.deps.Busy != nil && w.deps.Busy()
}

func sorted(set map[string]bool) []string {
	out := make([]string, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}
