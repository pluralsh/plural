// Package core is the devbox gateway proper (sections 4.6 to 4.6b): it serves devbox.v1.Gateway through the KAS
// tunnel, drives instance lifecycles on Substrate, forwards daemon events to console, proxies history reads to the
// box that holds the transcript, executes suspends and backstops, and resolves actors for the egress package.
package core

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/durationpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/pluralsh/console/go/deployment-operator/api/v1alpha1"
	devboxv1 "github.com/pluralsh/console/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/gateway/actors"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/gateway/egress"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/gateway/homes"
)

// Router reaches daemons through atenet-router (see package router).
type Router interface {
	Daemon(actor string) devboxv1.DaemonClient
	NewRequest(ctx context.Context, actor, method, pathAndQuery string) (*http.Request, error)
	RoundTrip(req *http.Request) (*http.Response, error)
}

// Egress is what the core needs from the egress package.
type Egress interface {
	Invalidate(instanceID string)
}

// CredentialService verifies sandbox callers and serves cached OIDC credentials (egress.Service).
type CredentialService interface {
	VerifyActorJWT(ctx context.Context, raw string) (*egress.Caller, error)
	InstanceCredential(ctx context.Context, instanceID string, sel *devboxv1.CredentialSelector) (*devboxv1.InstanceCredential, error)
}

// Seeds saves the JuiceFS homes of snapshotted instances (homedriver.Client).
type Seeds interface {
	SaveSeed(ctx context.Context, seedID, volumeID string) error
	DeleteSeed(ctx context.Context, seedID string) error
}

// Config tunes the core. Zero values take the defaults below.
type Config struct {
	GatewayID        string
	Version          string
	SubstrateVersion string
	// ClusterID is the console cluster, used until RegisterGateway reports it.
	ClusterID string
	// CredentialProviderRegistered and EgressAuthzRegistered are reported on registration.
	CredentialProviderRegistered bool
	EgressAuthzRegistered        bool

	// Harness endpoints handed to daemons in Initialize.
	ConsoleURL string
	AIProxyURL string
	// WorkbenchMCPURL is the base of console's workbench MCP; each instance gets <base>/devboxes/<instance-id>.
	WorkbenchMCPURL string
	// GatewayURL is where sandboxes reach the gateway's devbox MCP (GatewayURL + /mcp) and SandboxCredentials
	// (GatewayURL), through egress which injects the actor JWT.
	GatewayURL string
	// RequestTokenJWKS is passed to daemons to validate devbox-request-token. Empty disables validation.
	RequestTokenJWKS []byte

	HeartbeatInterval   time.Duration
	ReadyTimeout        time.Duration
	SuspendTimeout      time.Duration
	PrepareTimeout      time.Duration
	DrainTimeout        time.Duration
	SnapshotTimeout     time.Duration
	FlushInterval       time.Duration
	MaxBatch            int
	DeltaInterval       time.Duration
	MaxDeltaBatch       int
	BackstopInterval    time.Duration
	EvictionInterval    time.Duration
	HealthInterval      time.Duration
	StuckAfter          time.Duration
	UnresponsiveAfter   time.Duration
	StreamTokenTTL      time.Duration
	RegistrationBackoff time.Duration
	// AdoptRetry is the first wait before adopting an instance again while Substrate's API doesn't answer, as after a
	// node restart, when the gateway can start before it; the wait doubles up to AdoptRetryMax.
	AdoptRetry    time.Duration
	AdoptRetryMax time.Duration
	// UpdateInterval is how often the gateway applies its runners' instance update policies (runUpdatePolicy);
	// UpdateMoves bounds the moves that starts at once, and UpdateRetry is the least time before it tries an
	// instance again after a move that didn't happen.
	UpdateInterval time.Duration
	UpdateMoves    int
	UpdateRetry    time.Duration
}

func (c *Config) defaults() {
	set := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	set(&c.HeartbeatInterval, 30*time.Second)
	// A cold resume on a device (image pull plus restore) took about 4 minutes in testing.
	set(&c.ReadyTimeout, 10*time.Minute)
	set(&c.SuspendTimeout, 10*time.Minute)
	set(&c.PrepareTimeout, 30*time.Second)
	set(&c.DrainTimeout, 30*time.Second)
	set(&c.SnapshotTimeout, 30*time.Minute)
	set(&c.FlushInterval, 250*time.Millisecond)
	// one PushInstanceDeltas per interval for the whole gateway (see pushDeltas), not per instance
	set(&c.DeltaInterval, 200*time.Millisecond)
	set(&c.BackstopInterval, 30*time.Second)
	set(&c.EvictionInterval, 15*time.Second)
	set(&c.HealthInterval, 10*time.Second)
	set(&c.StuckAfter, 10*time.Minute)
	set(&c.UnresponsiveAfter, 5*time.Minute)
	set(&c.StreamTokenTTL, time.Minute)
	set(&c.RegistrationBackoff, 2*time.Second)
	set(&c.AdoptRetry, time.Second)
	set(&c.AdoptRetryMax, 30*time.Second)
	set(&c.UpdateInterval, 30*time.Second)
	set(&c.UpdateRetry, 10*time.Minute)
	if c.UpdateMoves <= 0 {
		c.UpdateMoves = 2
	}
	if c.MaxBatch <= 0 {
		c.MaxBatch = 256
	}
	if c.MaxDeltaBatch <= 0 {
		c.MaxDeltaBatch = 512
	}
	if c.GatewayID == "" {
		c.GatewayID = "devbox-gateway"
	}
}

// Deps are the core's collaborators.
type Deps struct {
	Ingest  devboxv1.IngestClient
	Actors  *actors.Client
	Router  Router
	Records Records
	Runners Runners
	// Egress is optional; when set, instance changes invalidate its caches.
	Egress Egress
	// Credentials is optional; SandboxCredentials needs it.
	Credentials CredentialService
	// Seeds is optional; without it snapshots of JuiceFS homes keep no copy of the home.
	Seeds Seeds
	// Homes are the drivers that seed external homes from their revision's golden home, by storage
	// (homedriver.Client); instances of a runner whose storage has none can't start.
	Homes map[v1alpha1.DevboxHomeStorage]homes.Driver
	Log   logr.Logger
	Now   func() time.Time
}

// Gateway is the core.
type Gateway struct {
	devboxv1.UnimplementedGatewayServer

	cfg  Config
	deps Deps
	log  logr.Logger
	now  func() time.Time

	// ctx bounds background work (provisioning, snapshots, forwarders); set by Run.
	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	// adopted, when set (by tests), is called once adoption of an instance is done.
	adopted func(id string)

	mu        sync.RWMutex
	instances map[string]*Instance
	byActor   map[string]*Instance
	clusterID string

	genMu   sync.Mutex
	lastGen uint64

	streams *streamRegistry

	// deltaOnce starts the gateway's delta pusher with its first forwarder.
	deltaOnce sync.Once

	evictionDisabled bool

	// updateSlots holds a token for every move runUpdatePolicy has under way (Config.UpdateMoves);
	// updateAttempts maps an instance ID to when it last started one.
	updateSlots    chan struct{}
	updateAttempts sync.Map
}

// New builds a Gateway. Call Run to start its background loops.
func New(cfg Config, deps Deps) (*Gateway, error) {
	cfg.defaults()
	if deps.Ingest == nil || deps.Actors == nil || deps.Router == nil || deps.Records == nil || deps.Runners == nil {
		return nil, errors.New("core: Ingest, Actors, Router, Records and Runners are required")
	}
	if deps.Log.GetSink() == nil {
		deps.Log = logr.Discard()
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Gateway{
		cfg:         cfg,
		deps:        deps,
		log:         deps.Log,
		now:         deps.Now,
		ctx:         ctx,
		cancel:      cancel,
		instances:   map[string]*Instance{},
		byActor:     map[string]*Instance{},
		clusterID:   cfg.ClusterID,
		streams:     newStreamRegistry(),
		updateSlots: make(chan struct{}, cfg.UpdateMoves),
	}, nil
}

// UseEgress wires the egress service, which itself needs the Gateway as its actor resolver. Call it before Run.
func (g *Gateway) UseEgress(e Egress, c CredentialService) {
	g.deps.Egress = e
	g.deps.Credentials = c
}

// Register adds the Gateway service to a gRPC server (the tunnel's in-process server).
func (g *Gateway) Register(s grpc.ServiceRegistrar) {
	devboxv1.RegisterGatewayServer(s, g)
}

// Run runs registration, heartbeats, backstops, eviction polling and the actor health loop until ctx is done,
// then stops event forwarders and waits for background operations.
func (g *Gateway) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	loops := []func(context.Context){g.runIngest, g.runBackstops, g.runEvictionWatch, g.runHealth, g.runUpdatePolicy}
	for _, loop := range loops {
		wg.Add(1)
		go func() {
			defer wg.Done()
			loop(ctx)
		}()
	}
	<-ctx.Done()
	wg.Wait()
	g.Shutdown()
	return nil
}

// Shutdown stops forwarders and background operations. Instances keep running on Substrate.
func (g *Gateway) Shutdown() {
	g.cancel()
	for _, inst := range g.list() {
		inst.stopForwarder()
	}
	g.wg.Wait()
}

func (g *Gateway) goBackground(fn func(ctx context.Context)) {
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		fn(g.ctx)
	}()
}

// ---- registry ----

func (g *Gateway) get(id string) *Instance {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.instances[id]
}

func (g *Gateway) list() []*Instance {
	g.mu.RLock()
	defer g.mu.RUnlock()
	out := make([]*Instance, 0, len(g.instances))
	for _, i := range g.instances {
		out = append(out, i)
	}
	return out
}

// CountByStatus counts managed instances in a status (metrics).
func (g *Gateway) CountByStatus(st devboxv1.InstanceStatus) int {
	n := 0
	for _, inst := range g.list() {
		if inst.status() == st {
			n++
		}
	}
	return n
}

func (g *Gateway) add(inst *Instance) *Instance {
	g.mu.Lock()
	defer g.mu.Unlock()
	if cur, ok := g.instances[inst.ID]; ok {
		return cur
	}
	g.instances[inst.ID] = inst
	g.byActor[inst.ActorID()] = inst
	return inst
}

func (g *Gateway) remove(inst *Instance) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.instances[inst.ID] == inst {
		delete(g.instances, inst.ID)
		delete(g.byActor, inst.ActorID())
		g.updateAttempts.Delete(inst.ID)
	}
}

func (g *Gateway) byActorID(actorID string) *Instance {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.byActor[actorID]
}

func (g *Gateway) cluster() string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.clusterID
}

// nextGeneration orders status reports across restarts: nanosecond timestamps, strictly increasing.
func (g *Gateway) nextGeneration() uint64 {
	g.genMu.Lock()
	defer g.genMu.Unlock()
	n := uint64(g.now().UnixNano())
	if n <= g.lastGen {
		n = g.lastGen + 1
	}
	g.lastGen = n
	return n
}

// ---- status reporting ----

type statusUpdate struct {
	status  devboxv1.InstanceStatus
	reason  devboxv1.SuspendReason
	message string
	err     *devboxv1.ErrorDetail
	// crash is why the box crashed, set only on the report of its revert (see recoverCrashLocked)
	crash string
}

// setStatus records a status, persists the instance record and reports to console.
func (g *Gateway) setStatus(ctx context.Context, inst *Instance, u statusUpdate) {
	now := g.now()
	// held until the report is sent, so a reset report in flight is never overtaken (see reportOrdered)
	inst.resetting.Lock()
	inst.mu.Lock()
	// idleness is the awake daemon's: it doesn't outlive a suspend, and a resumed daemon reports its own
	if !awake(inst.rec.status()) || !awake(u.status) {
		inst.idle = nil
	}
	was := inst.rec.status()
	inst.rec.Status = u.status.String()
	// a newer status supersedes a report still pending (reportSuspended)
	inst.pendingReport = nil
	inst.rec.SuspendReason = ""
	if u.status == devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED {
		inst.rec.SuspendReason = u.reason.String()
		inst.rec.SuspendedAt = now
	}
	if u.status == devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING {
		// A box already running carries on its run: it was adopted after a gateway restart, or a snapshot failed to
		// suspend it. One adopted mid-snapshot may have been suspended since, so its run starts over.
		same := was == devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING ||
			(was == devboxv1.InstanceStatus_INSTANCE_STATUS_SNAPSHOTTING && !inst.adopting)
		if !same || inst.rec.AwakeSince.IsZero() {
			inst.rec.AwakeSince, inst.rec.CeilingDue = now, false
		}
		inst.lastContact = now
	}
	inst.rec.Message = u.message
	inst.rec.UpdatedAt = now
	rec := inst.rec
	// taken under inst.mu, so reports of this record order the same way its changes did (see resetIndex)
	req := statusReport(&rec, inst.idle)
	req.Status, req.SuspendReason, req.Message, req.Error = u.status, u.reason, u.message, u.err
	req.Generation, req.Crash = g.nextGeneration(), u.crash
	inst.mu.Unlock()

	if err := g.save(ctx, inst); err != nil {
		g.log.Error(err, "persisting instance record", "instance", inst.ID)
	}
	g.report(ctx, req)
	inst.resetting.Unlock()
	if rec.IndexReset {
		g.resetIndex(ctx, inst)
	}
}

// statusReport is the record as console sees it.
func statusReport(rec *Record, idle *devboxv1.IdleState) *devboxv1.ReportInstanceStatusRequest {
	return &devboxv1.ReportInstanceStatusRequest{
		InstanceId:       rec.InstanceID,
		Status:           rec.status(),
		SuspendReason:    devboxv1.SuspendReason(devboxv1.SuspendReason_value[rec.SuspendReason]),
		Message:          rec.Message,
		ActorId:          rec.ActorID(),
		ImageDigest:      rec.ImageDigest,
		TemplateRevision: rec.TemplateRevision,
		Idle:             idle,
		DaemonVersion:    rec.DaemonVersion,
		RebaseState:      rec.rebaseState(),
		RebaseMessage:    rec.RebaseMessage,
		RebaseRevision:   rec.RebaseRevision,
		UpdateDeadline:   rec.updateDeadline(),
	}
}

// updateDeadline is the record's UpdateDeadline as reported: every report of the record carries it, and console
// clears its copy when one doesn't.
func (r *Record) updateDeadline() *timestamppb.Timestamp {
	if r.UpdateDeadline == nil {
		return nil
	}
	return timestamppb.New(*r.UpdateDeadline)
}

// reportRecord persists the record and reports it without a status change, so a suspended instance keeps its
// suspend time and reason. It's ordered with the instance's other reports like setStatus's (see reportOrdered).
func (g *Gateway) reportRecord(ctx context.Context, inst *Instance) {
	inst.resetting.Lock()
	defer inst.resetting.Unlock()
	inst.mu.Lock()
	inst.rec.UpdatedAt = g.now()
	rec := inst.rec
	req := statusReport(&rec, inst.idle)
	req.Generation = g.nextGeneration()
	inst.mu.Unlock()
	if err := g.save(ctx, inst); err != nil {
		g.log.Error(err, "persisting instance record", "instance", inst.ID)
	}
	g.report(ctx, req)
}

// reportOrdered sends a status report of inst that build makes from its record, under inst.resetting, the lock
// reset reports are sent under, and inst.mu, where it takes its generation: so a report carries the record as of its
// generation, and one of an older record can't overtake a newer one (an update deadline set since, say) and undo it.
// Console answers a report older than one it has applied without applying it, index_reset included, and the gateway
// takes that answer as the reset applied: so no status report may get a newer generation while a reset report is in
// flight, or the box's restored events would be forwarded to an index that was never reset, and dropped. A report
// console treats as stale is then only ever a copy of one already applied. Returns the report and whether console
// acknowledged it.
func (g *Gateway) reportOrdered(ctx context.Context, inst *Instance, build func(rec *Record) *devboxv1.ReportInstanceStatusRequest) (*devboxv1.ReportInstanceStatusRequest, bool) {
	inst.resetting.Lock()
	defer inst.resetting.Unlock()
	inst.mu.Lock()
	rec := inst.rec
	req := build(&rec)
	req.Generation = g.nextGeneration()
	inst.mu.Unlock()
	return req, g.report(ctx, req)
}

// report sends a status report, retrying briefly; false means console never acknowledged it.
func (g *Gateway) report(ctx context.Context, req *devboxv1.ReportInstanceStatusRequest) bool {
	req.ObservedAt = timestamppb.New(g.now())
	if req.Generation == 0 {
		req.Generation = g.nextGeneration()
	}
	for attempt := range 3 {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		_, err := g.deps.Ingest.ReportInstanceStatus(rctx, req)
		cancel()
		if err == nil {
			return true
		}
		g.log.Error(err, "reporting instance status", "instance", req.GetInstanceId(), "status", req.GetStatus(), "attempt", attempt+1)
		time.Sleep(time.Duration(attempt+1) * 200 * time.Millisecond)
	}
	return false
}

// save persists inst's record as it is once earlier saves are done. A write replaces the whole record, so one taken
// before another change and written after it would undo that change.
func (g *Gateway) save(ctx context.Context, inst *Instance) error {
	inst.saving.Lock()
	defer inst.saving.Unlock()
	rec := inst.record()
	return g.persist(ctx, &rec)
}

// persist writes a record. Called with inst.saving held (see save).
func (g *Gateway) persist(ctx context.Context, rec *Record) error {
	return g.deps.Records.Put(context.WithoutCancel(ctx), rec)
}

func (g *Gateway) loadRecord(ctx context.Context, id string) (*Record, error) {
	return g.deps.Records.Get(ctx, id)
}

// ---- helpers ----

var nonName = regexp.MustCompile(`[^a-z0-9-]+`)

// ActorName is the Substrate actor name of an instance: a DNS label derived from the instance ID.
func ActorName(instanceID string) string {
	n := "dbx-" + strings.Trim(nonName.ReplaceAllString(strings.ToLower(instanceID), "-"), "-")
	if len(n) > 63 {
		n = strings.TrimRight(n[:63], "-")
	}
	return n
}

// SnapshotSeedID is the JuiceFS seed holding a snapshot's home. Seeds are global, so it carries the atespace, and
// its "tag" segment keeps it apart from the operator's <atespace>.<template> golden seeds.
func SnapshotSeedID(tag actors.Ref) string {
	return tag.Atespace + ".tag." + tag.Name
}

// SnapshotTagName is the Substrate tag of a snapshot.
func SnapshotTagName(snapshotID string) string {
	n := "snap-" + strings.Trim(nonName.ReplaceAllString(strings.ToLower(snapshotID), "-"), "-")
	if len(n) > 63 {
		n = strings.TrimRight(n[:63], "-")
	}
	return n
}

func hostOf(raw string) string {
	if raw == "" {
		return ""
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// IdlePolicy defaults (section 4.6a).
var defaultIdlePolicy = &devboxv1.IdlePolicy{
	ActivityWindow:      durationpb.New(2 * time.Minute),
	CpuThresholdPercent: 5,
	GracePeriod:         durationpb.New(5 * time.Minute),
	MaxDeferral:         durationpb.New(12 * time.Hour),
	MaxContinuousAwake:  durationpb.New(24 * time.Hour),
	CompleteAfter:       durationpb.New(14 * 24 * time.Hour),
}

func policyDuration(p *devboxv1.IdlePolicy, get func(*devboxv1.IdlePolicy) *durationpb.Duration) time.Duration {
	if d := get(p); d != nil && d.AsDuration() > 0 {
		return d.AsDuration()
	}
	return get(defaultIdlePolicy).AsDuration()
}
