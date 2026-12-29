// Package actors is the gateway's Substrate client (DBX-32): the actor lifecycle, egress policies, tags and
// worker drain state, on top of the vendored substrate.ateapi.v1 bindings in pkg/devbox/substrate/ateapi.
//
// pkg/devbox/substrate (the operator's client) covers atespaces and templates; this package covers what only the
// gateway does. Every call is idempotent: creates return the existing object on AlreadyExists and deletes treat
// NotFound as success.
package actors

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/gateway/egress"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/gateway/egress/rules"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/substrate"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/substrate/ateapi"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/zones"
)

const (
	// EgressPolicyName is the name of an actor's singleton egress policy.
	EgressPolicyName = "default"

	pageSize     = 500
	pollInterval = time.Second
)

// Ref names an actor or tag.
type Ref struct {
	Atespace string
	Name     string
}

func (r Ref) String() string { return r.Atespace + "/" + r.Name }

func (r Ref) object() *ateapi.ObjectRef { return &ateapi.ObjectRef{Atespace: r.Atespace, Name: r.Name} }

// ParseRef parses "<atespace>/<name>", the actor ID format egress uses. A bare name takes defaultAtespace.
func ParseRef(s, defaultAtespace string) Ref {
	if atespace, name, ok := strings.Cut(s, "/"); ok {
		return Ref{Atespace: atespace, Name: name}
	}
	return Ref{Atespace: defaultAtespace, Name: s}
}

// Client wraps substrate.ateapi.v1.Control.
type Client struct {
	control  ateapi.ControlClient
	conn     *grpc.ClientConn
	poll     time.Duration
	backoff  time.Duration
	roomPoll time.Duration
	demand   Demand
	// resuming counts the instances (not warm actors) inside Resume.
	resuming atomic.Int64
	// waiting counts those of them turned away for lack of room.
	waiting atomic.Int64
}

// Demand records actors waiting for a worker in the zone they're pinned to, which the operator's autoscaler
// counts: Substrate turns their resume away and leaves them suspended, so it can't see them otherwise.
type Demand interface {
	Want(ctx context.Context, atespace, actor, zone string) error
	Done(ctx context.Context, atespace, actor string) error
}

// Dial connects to ate-api-server like substrate.Dial: TLS with the servicedns CA bundle, plus the projected
// ServiceAccount token re-read on every call.
func Dial(cfg substrate.Config) (*Client, error) {
	if cfg.Address == "" {
		cfg.Address = substrate.DefaultAddress
	}
	if cfg.ServerName == "" {
		cfg.ServerName = strings.Split(cfg.Address, ":")[0]
	}
	pool := x509.NewCertPool()
	ca, err := os.ReadFile(cfg.CAFile)
	if err != nil {
		return nil, fmt.Errorf("reading substrate CA bundle: %w", err)
	}
	if !pool.AppendCertsFromPEM(ca) {
		return nil, fmt.Errorf("no certificates in substrate CA bundle %s", cfg.CAFile)
	}
	conn, err := grpc.NewClient(cfg.Address,
		grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{RootCAs: pool, ServerName: cfg.ServerName, MinVersion: tls.VersionTLS12})),
		grpc.WithPerRPCCredentials(tokenFile(cfg.TokenFile)),
	)
	if err != nil {
		return nil, err
	}
	c := New(ateapi.NewControlClient(conn))
	c.conn = conn
	return c, nil
}

// New wraps an existing Control client.
func New(control ateapi.ControlClient) *Client {
	return &Client{control: control, poll: pollInterval, backoff: retryBackoff, roomPoll: roomPoll}
}

// WithPollInterval sets how often the Wait* helpers poll and, at most, how long Suspend, Resume and SetTemplate
// back off between attempts; tests shorten it.
func (c *Client) WithPollInterval(d time.Duration) *Client {
	c.poll = d
	c.backoff = min(c.backoff, d)
	c.roomPoll = min(c.roomPoll, d)
	return c
}

// InstanceResuming reports whether an instance (not a warm actor) is being resumed, or waiting for a worker with
// room, through this client.
func (c *Client) InstanceResuming() bool {
	return c.resuming.Load() > 0
}

// InstanceWaiting reports whether an instance (not a warm actor) being resumed through this client was turned away
// because no worker has room.
func (c *Client) InstanceWaiting() bool {
	return c.waiting.Load() > 0
}

// WithDemand records the actors Resume waits on a zone for.
func (c *Client) WithDemand(d Demand) *Client {
	c.demand = d
	return c
}

func (c *Client) Close() error {
	if c.conn == nil {
		return nil
	}
	return c.conn.Close()
}

type tokenFile string

func (t tokenFile) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	token, err := os.ReadFile(string(t))
	if err != nil {
		return nil, fmt.Errorf("reading substrate token: %w", err)
	}
	return map[string]string{"authorization": "Bearer " + strings.TrimSpace(string(token))}, nil
}

func (tokenFile) RequireTransportSecurity() bool { return true }

func ignoreNotFound(err error) error {
	if substrate.IsNotFound(err) {
		return nil
	}
	return err
}

// ---- actors ----

// Spec describes an actor to create.
type Spec struct {
	Ref Ref
	// Template is the ActorTemplate name, in Ref.Atespace.
	Template string
	// SourceTag seeds the actor's first resume from a tag (golden or snapshot), in Ref.Atespace. Empty takes the
	// template's golden tag.
	SourceTag string
	// Preview opts the call into Substrate preview features, which templates with external volumes need.
	Preview bool
	// Zone pins the actor to the workers of that zone's pool, where its home lives.
	Zone string
}

// CreateActor creates a suspended actor, or returns the existing one.
func (c *Client) CreateActor(ctx context.Context, spec Spec) (*ateapi.Actor, error) {
	if spec.Preview {
		ctx = metadata.AppendToOutgoingContext(ctx, substrate.PreviewHeader, "true")
	}
	actor := &ateapi.Actor{
		Metadata:      &ateapi.ResourceMetadata{Atespace: spec.Ref.Atespace, Name: spec.Ref.Name},
		ActorTemplate: &ateapi.ObjectRef{Atespace: spec.Ref.Atespace, Name: spec.Template},
	}
	if spec.SourceTag != "" {
		actor.SourceTag = &ateapi.ObjectRef{Atespace: spec.Ref.Atespace, Name: spec.SourceTag}
	}
	if spec.Zone != "" {
		actor.WorkerSelector = zones.Selector(spec.Zone)
	}
	created, err := c.control.CreateActor(ctx, &ateapi.CreateActorRequest{Actor: actor})
	if substrate.IsAlreadyExists(err) {
		return c.GetActor(ctx, spec.Ref)
	}
	return created, err
}

func (c *Client) GetActor(ctx context.Context, ref Ref) (*ateapi.Actor, error) {
	return c.control.GetActor(ctx, &ateapi.GetActorRequest{Actor: ref.object()})
}

func (c *Client) GetActorTemplate(ctx context.Context, ref Ref) (*ateapi.ActorTemplate, error) {
	return c.control.GetActorTemplate(ctx, &ateapi.GetActorTemplateRequest{ActorTemplate: ref.object()})
}

// setTemplateAttempts bounds SetTemplate's retries of an update another operation got in the way of.
const setTemplateAttempts = 4

// suspendBeforeMoveTimeout bounds SetTemplate's suspend of a running actor, a durable snapshot with the home in it,
// as long as the gateway gives its own suspends by default.
const suspendBeforeMoveTimeout = 10 * time.Minute

// SetTemplate points a (suspended) actor at another template; its next resume restores volume data and
// cold-boots (filesystem fidelity). Substrate only accepts templates with the actor's volumes and container
// mounts, and only changes a suspended actor's: a crashed one is first reverted to its last snapshot, as a resume
// would, and a running one suspended (durably, as its next start restores from it, for at most
// suspendBeforeMoveTimeout). Callers only move actors they suspended, but a call through the router that raced the
// suspend resumes the actor again. Like Suspend and Resume, it backs off and retries what another attempt can get
// past (retryable): an update that lost to a concurrent write (it carries the version it read), an operation in
// flight that still holds the actor, such as a suspend still detaching an external home, or Substrate briefly
// unreachable.
func (c *Client) SetTemplate(ctx context.Context, ref Ref, template string) error {
	return c.SetTemplateReverting(ctx, ref, template, nil)
}

// SetTemplateReverting is SetTemplate calling beforeRevert, when not nil, each time before it reverts a crashed
// actor, as ResumeReverting does: the gateway records the revert, so console resets its index of the box.
func (c *Client) SetTemplateReverting(ctx context.Context, ref Ref, template string, beforeRevert func()) error {
	return c.converge(ctx, setTemplateAttempts, func() (bool, error) {
		actor, err := c.GetActor(ctx, ref)
		if err != nil {
			return false, err
		}
		if actor.GetActorTemplate().GetName() == template {
			return true, nil
		}
		switch actor.GetStatus().GetState() {
		case ateapi.ActorState_ACTOR_STATE_CRASHED:
			if beforeRevert != nil {
				beforeRevert()
			}
			if err := c.Revert(ctx, ref); err != nil {
				return false, fmt.Errorf("reverting the crashed actor: %w", err)
			}
			if actor, err = c.GetActor(ctx, ref); err != nil {
				return false, err
			}
		case ateapi.ActorState_ACTOR_STATE_RUNNING:
			sctx, cancel := context.WithTimeout(ctx, suspendBeforeMoveTimeout)
			serr := c.Suspend(sctx, ref, true)
			cancel()
			if serr != nil {
				// not wrapped: Suspend already retried until its bound, so SetTemplate mustn't retry it again
				return false, fmt.Errorf("suspending the running actor: %s", serr.Error())
			}
			if actor, err = c.GetActor(ctx, ref); err != nil {
				return false, err
			}
		}
		actor.ActorTemplate = &ateapi.ObjectRef{Atespace: ref.Atespace, Name: template}
		actor.Status = nil
		_, err = c.control.UpdateActor(ctx, &ateapi.UpdateActorRequest{Actor: actor})
		return err == nil, err
	})
}

// SetZone pins a (suspended) actor to another zone's workers from its next resume.
func (c *Client) SetZone(ctx context.Context, ref Ref, zone string) error {
	actor, err := c.GetActor(ctx, ref)
	if err != nil {
		return err
	}
	if zones.OfActor(actor) == zone {
		return nil
	}
	actor.WorkerSelector = zones.Selector(zone)
	actor.Status = nil
	_, err = c.control.UpdateActor(ctx, &ateapi.UpdateActorRequest{Actor: actor})
	return err
}

// Substrate's actor workflows are re-entrant: a suspend or resume that failed midway leaves the actor SUSPENDING or
// RESUMING, and calling the same RPC again finishes it. An operation in flight holds the actor's lease, and others
// get Aborted until it ends. Suspend and Resume converge on that: they retry until the actor reaches the state or
// ctx ends, repairing whatever an interrupted operation left behind.
const (
	retryBackoff    = 2 * time.Second
	maxRetryBackoff = 15 * time.Second

	// roomPoll is how often an instance asks again for a worker with room. It doesn't back off: someone is waiting
	// for the box, room can appear at any moment (a warm actor deleted, a new worker), and Substrate turns a resume
	// away in milliseconds.
	roomPoll = 500 * time.Millisecond
	// demandInterval is how often an instance waiting for room renews its demand, well inside zones.DemandTTL.
	demandInterval = 10 * time.Second
)

// noRoomError is a resume turned away because no worker has room, which converge retries every roomPoll.
type noRoomError struct{ error }

func (e noRoomError) Unwrap() error { return e.error }

// Retryable is an error another attempt can get past: an operation in flight, or Substrate or the worker briefly
// unreachable (it can place a restore on a worker that just went away).
func Retryable(err error) bool {
	switch status.Code(err) {
	case codes.Aborted, codes.Unavailable:
		return true
	}
	return false
}

// untilDone makes converge retry until step is done or ctx ends.
const untilDone = 0

// converge runs step until it reports done, backing off between attempts, for at most attempts attempts
// (untilDone: no limit). A noRoomError is retried every roomPoll instead. step returns done, or the error to end
// with when it isn't retryable; the last error is returned when the attempts run out or ctx ends.
func (c *Client) converge(ctx context.Context, attempts int, step func() (bool, error)) error {
	backoff := c.backoff
	for attempt := 1; ; attempt++ {
		done, err := step()
		if done {
			return nil
		}
		if err != nil && !Retryable(err) || attempt == attempts {
			return err
		}
		wait := backoff
		if noRoom := (noRoomError{}); errors.As(err, &noRoom) {
			wait, backoff = c.roomPoll, c.backoff
		} else {
			backoff = min(backoff*2, maxRetryBackoff)
		}
		select {
		case <-ctx.Done():
			return errors.Join(err, ctx.Err())
		case <-time.After(wait):
		}
	}
}

// Suspend suspends an actor and finishes one an earlier suspend left SUSPENDING. Synchronous suspends return once
// the snapshot is durable (needed before eviction and tagging); asynchronous ones once the actor is suspended
// locally.
func (c *Client) Suspend(ctx context.Context, ref Ref, synchronous bool) error {
	return c.converge(ctx, untilDone, func() (bool, error) {
		err := c.suspendOnce(ctx, ref, synchronous)
		if err == nil {
			return true, nil
		}
		if status.Code(err) == codes.FailedPrecondition {
			a, gerr := c.GetActor(ctx, ref)
			switch {
			case gerr != nil:
				return false, gerr
			case a.GetStatus().GetState() == ateapi.ActorState_ACTOR_STATE_SUSPENDED:
				return true, nil
			case transient(a.GetStatus().GetState()):
				// another operation is moving it; check again once it's done
				return false, status.Error(codes.Aborted, err.Error())
			}
		}
		return false, err
	})
}

func (c *Client) suspendOnce(ctx context.Context, ref Ref, synchronous bool) error {
	mode := ateapi.DurabilityMode_DURABILITY_MODE_ASYNCHRONOUS
	if synchronous {
		mode = ateapi.DurabilityMode_DURABILITY_MODE_SYNCHRONOUS
	}
	_, err := c.control.SuspendActor(ctx, &ateapi.SuspendActorRequest{Actor: ref.object(), Options: &ateapi.SuspendOptions{Mode: mode}})
	return err
}

// transient states end on their own, or when the operation that left them is re-entered; Resume re-enters
// suspends and reverts, and a resume re-enters itself.
func transient(s ateapi.ActorState) bool {
	switch s {
	case ateapi.ActorState_ACTOR_STATE_RESUMING, ateapi.ActorState_ACTOR_STATE_SUSPENDING, ateapi.ActorState_ACTOR_STATE_REVERTING:
		return true
	}
	return false
}

// Resume resumes an actor, first finishing a suspend that was interrupted and reverting a crashed actor to its
// last snapshot. It returns once Substrate accepted the resume; WaitState waits for RUNNING. When no worker has
// room, an instance waits until ctx ends, recorded as demand (in its zone, when pinned to one) so the autoscaler
// starts a worker for it; giving up sooner only left the retry to whoever asked next, a viewer ping or a click,
// while the autoscaler never saw the shortfall. A warm actor doesn't wait: it returns ResourceExhausted.
func (c *Client) Resume(ctx context.Context, ref Ref) error {
	return c.ResumeReverting(ctx, ref, nil)
}

// ResumeReverting is Resume calling beforeRevert, when not nil, each time before it reverts the actor.
func (c *Client) ResumeReverting(ctx context.Context, ref Ref, beforeRevert func()) error {
	if !substrate.IsWarmActor(ref.Name) {
		c.resuming.Add(1)
		defer c.resuming.Add(-1)
	}
	var wanted time.Time
	var exhausted error
	zone, full, waiting := "", false, false
	defer func() {
		if full {
			c.waiting.Add(-1)
		}
		if waiting {
			dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			_ = c.demand.Done(dctx, ref.Atespace, ref.Name)
		}
	}()
	err := c.converge(ctx, untilDone, func() (bool, error) {
		_, err := c.control.ResumeActor(ctx, &ateapi.ResumeActorRequest{Actor: ref.object()})
		exhausted = nil
		if err == nil {
			return true, nil
		}
		if status.Code(err) == codes.ResourceExhausted {
			// a warm actor gives up at once: retrying, it would take the next slot to come free from an instance
			if substrate.IsWarmActor(ref.Name) {
				return false, err
			}
			exhausted = err
			if !full {
				full = true
				c.waiting.Add(1)
				if a, gerr := c.GetActor(ctx, ref); gerr == nil {
					zone = zones.OfActor(a)
				}
			}
			// an instance waiting for room is demand the autoscaler can't see otherwise, zoned or not
			if c.demand != nil && (wanted.IsZero() || time.Since(wanted) >= demandInterval) {
				if derr := c.demand.Want(ctx, ref.Atespace, ref.Name, zone); derr == nil {
					waiting, wanted = true, time.Now()
				}
			}
			return false, noRoomError{status.Error(codes.Aborted, err.Error())}
		}
		if status.Code(err) != codes.FailedPrecondition && !Retryable(err) {
			return false, err
		}
		a, gerr := c.GetActor(ctx, ref)
		if gerr != nil {
			return false, err
		}
		// a retry re-enters the resume, so a RESUMING actor whose resume died gets finished rather than waited on
		again := status.Error(codes.Aborted, err.Error())
		switch st := a.GetStatus().GetState(); {
		case st == ateapi.ActorState_ACTOR_STATE_RUNNING:
			return true, nil
		case st == ateapi.ActorState_ACTOR_STATE_SUSPENDING:
			// a suspend that didn't finish; re-entering it lands the actor SUSPENDED
			if serr := c.suspendOnce(ctx, ref, false); serr != nil && !Retryable(serr) {
				return false, serr
			}
			return false, again
		case st == ateapi.ActorState_ACTOR_STATE_CRASHED, st == ateapi.ActorState_ACTOR_STATE_REVERTING:
			// a revert that died midway (its node's atelet unreachable, say) stays REVERTING until it's re-entered
			if beforeRevert != nil {
				beforeRevert()
			}
			if rerr := c.Revert(ctx, ref); rerr != nil && !Retryable(rerr) {
				return false, rerr
			}
			return false, again
		case transient(st), Retryable(err):
			return false, again
		}
		return false, err
	})
	if exhausted != nil && ctx.Err() != nil {
		return errors.Join(exhausted, ctx.Err())
	}
	return err
}

// Revert returns a crashed actor to its last good snapshot (suspended).
func (c *Client) Revert(ctx context.Context, ref Ref) error {
	_, err := c.control.RevertActor(ctx, &ateapi.RevertActorRequest{Actor: ref.object()})
	return err
}

// DeleteActor deletes an actor and its egress policy.
func (c *Client) DeleteActor(ctx context.Context, ref Ref) error {
	if err := c.DeleteEgressPolicy(ctx, ref); err != nil {
		return err
	}
	_, err := c.control.DeleteActor(ctx, &ateapi.DeleteActorRequest{Actor: ref.object()})
	return ignoreNotFound(err)
}

// ErrCrashed is returned by WaitState when the actor crashed while waiting.
var ErrCrashed = errors.New("actor crashed")

// WaitState polls until the actor reaches one of the states. A crash ends the wait with ErrCrashed unless
// CRASHED is one of the states.
func (c *Client) WaitState(ctx context.Context, ref Ref, states ...ateapi.ActorState) (*ateapi.Actor, error) {
	want := map[ateapi.ActorState]bool{}
	for _, s := range states {
		want[s] = true
	}
	t := time.NewTicker(c.poll)
	defer t.Stop()
	for {
		a, err := c.GetActor(ctx, ref)
		if err != nil {
			return nil, err
		}
		st := a.GetStatus().GetState()
		if want[st] {
			return a, nil
		}
		if st == ateapi.ActorState_ACTOR_STATE_CRASHED {
			return a, fmt.Errorf("%w: %s", ErrCrashed, a.GetStatus().GetCrash().String())
		}
		select {
		case <-ctx.Done():
			return a, fmt.Errorf("waiting for actor %s (state %s): %w", ref, st, ctx.Err())
		case <-t.C:
		}
	}
}

// ListActors returns every actor in an atespace.
func (c *Client) ListActors(ctx context.Context, atespace string) ([]*ateapi.Actor, error) {
	var out []*ateapi.Actor
	token := ""
	for {
		resp, err := c.control.ListActors(ctx, &ateapi.ListActorsRequest{Atespace: atespace, Options: &ateapi.ListOptions{PageSize: pageSize, PageToken: token}})
		if err != nil {
			return nil, err
		}
		out = append(out, resp.GetActors()...)
		if token = resp.GetNextPageToken(); token == "" {
			return out, nil
		}
	}
}

// DrainingWorkers returns the names of workers being drained: their actors get SIGTERM and must be suspended
// synchronously within the drain window.
func (c *Client) DrainingWorkers(ctx context.Context) (map[string]bool, error) {
	workers, err := c.ListWorkers(ctx)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, w := range workers {
		if w.GetStatus().GetState() == ateapi.WorkerState_WORKER_STATE_DRAINING {
			out[w.GetMetadata().GetName()] = true
		}
	}
	return out, nil
}

// ListWorkers returns every Substrate worker.
func (c *Client) ListWorkers(ctx context.Context) ([]*ateapi.Worker, error) {
	var out []*ateapi.Worker
	token := ""
	for {
		resp, err := c.control.ListWorkers(ctx, &ateapi.ListWorkersRequest{Options: &ateapi.ListOptions{PageSize: pageSize, PageToken: token}})
		if err != nil {
			return nil, err
		}
		out = append(out, resp.GetWorkers()...)
		if token = resp.GetNextPageToken(); token == "" {
			return out, nil
		}
	}
}

// ---- egress policies ----

// ApplyEgressPolicy creates or replaces an actor's egress policy.
func (c *Client) ApplyEgressPolicy(ctx context.Context, ref Ref, rules []*ateapi.EgressRule) error {
	policy := &ateapi.EgressPolicy{
		Metadata: &ateapi.ResourceMetadata{Atespace: ref.Atespace, Name: EgressPolicyName},
		Rules:    rules,
	}
	_, err := c.control.CreateActorEgressPolicy(ctx, &ateapi.CreateActorEgressPolicyRequest{Actor: ref.object(), EgressPolicy: policy})
	if !substrate.IsAlreadyExists(err) {
		return err
	}
	cur, err := c.control.GetActorEgressPolicy(ctx, &ateapi.GetActorEgressPolicyRequest{Actor: ref.object(), Name: EgressPolicyName})
	if err != nil {
		return err
	}
	policy.Metadata.Uid = cur.GetMetadata().GetUid()
	policy.Metadata.Version = cur.GetMetadata().GetVersion()
	_, err = c.control.UpdateActorEgressPolicy(ctx, &ateapi.UpdateActorEgressPolicyRequest{Actor: ref.object(), EgressPolicy: policy})
	return err
}

func (c *Client) DeleteEgressPolicy(ctx context.Context, ref Ref) error {
	_, err := c.control.DeleteActorEgressPolicy(ctx, &ateapi.DeleteActorEgressPolicyRequest{Actor: ref.object(), Name: EgressPolicyName})
	return ignoreNotFound(err)
}

// EgressRules converts an egress policy to Substrate rules.
func EgressRules(p egress.Policy) []*ateapi.EgressRule { return rules.ATE(p) }

// ---- tags ----

// CreateTag tags a suspended actor's latest snapshot, or returns the existing tag.
func (c *Client) CreateTag(ctx context.Context, tag Ref, source Ref) (*ateapi.Tag, error) {
	t, err := c.control.CreateTag(ctx, &ateapi.CreateTagRequest{Tag: &ateapi.Tag{
		Metadata:    &ateapi.ResourceMetadata{Atespace: tag.Atespace, Name: tag.Name},
		Scope:       ateapi.TagScope_TAG_SCOPE_ATESPACE,
		SourceActor: source.object(),
	}})
	if substrate.IsAlreadyExists(err) {
		return c.GetTag(ctx, tag)
	}
	return t, err
}

func (c *Client) GetTag(ctx context.Context, tag Ref) (*ateapi.Tag, error) {
	return c.control.GetTag(ctx, &ateapi.GetTagRequest{Tag: tag.object()})
}

// WaitTag polls until the tag's snapshot copy completed.
func (c *Client) WaitTag(ctx context.Context, tag Ref) (*ateapi.Tag, error) {
	t := time.NewTicker(c.poll)
	defer t.Stop()
	for {
		tg, err := c.GetTag(ctx, tag)
		if err != nil {
			return nil, err
		}
		if tg.GetStatus().GetSnapshot().GetDurableSnapshot().GetState() == ateapi.SnapshotStorageState_SNAPSHOT_STORAGE_STATE_COMPLETED {
			return tg, nil
		}
		select {
		case <-ctx.Done():
			return tg, fmt.Errorf("waiting for tag %s: %w", tag, ctx.Err())
		case <-t.C:
		}
	}
}

func (c *Client) DeleteTag(ctx context.Context, tag Ref) error {
	_, err := c.control.DeleteTag(ctx, &ateapi.DeleteTagRequest{Tag: tag.object()})
	return ignoreNotFound(err)
}

// ExternalVolumeID is the storage volume of an actor's external volume, empty until Substrate provisions it.
func ExternalVolumeID(a *ateapi.Actor, volume string) string {
	for _, v := range a.GetStatus().GetExternalVolumes().GetVolumes() {
		if v.GetName() == volume {
			return v.GetStorageVolumeId()
		}
	}
	return ""
}

// TagFidelity reports whether a tag holds memory or only filesystem state.
func TagFidelity(t *ateapi.Tag) ateapi.SnapshotFidelity {
	return t.GetStatus().GetSnapshot().GetFidelity()
}
