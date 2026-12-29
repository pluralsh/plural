package core

import (
	"context"
	"slices"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	sessionarchive "github.com/pluralsh/console/go/deployment-operator/pkg/agentrun-harness/tool/artifacts/session"
	devboxv1 "github.com/pluralsh/console/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/gateway/actors"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/gitremote"
	"github.com/pluralsh/console/go/deployment-operator/pkg/devbox/substrate"
)

// ---- instance lifecycle ----

func (g *Gateway) CreateInstance(ctx context.Context, req *devboxv1.CreateInstanceRequest) (*devboxv1.CreateInstanceResponse, error) {
	return g.create(ctx, req, nil)
}

func (g *Gateway) CreateAgentRunInstance(ctx context.Context, req *devboxv1.StartFromSnapshotRequest) (*devboxv1.CreateInstanceResponse, error) {
	if !req.GetInstance().GetAgentRun() {
		return nil, status.Error(codes.InvalidArgument, "managed instance required")
	}
	if req.GetSnapshot() != nil {
		return g.StartFromSnapshot(ctx, req)
	}
	return g.CreateInstance(ctx, req.GetInstance())
}

func (g *Gateway) StartFromSnapshot(ctx context.Context, req *devboxv1.StartFromSnapshotRequest) (*devboxv1.CreateInstanceResponse, error) {
	if req.GetInstance() == nil || req.GetSnapshot().GetTag() == "" {
		return nil, status.Error(codes.InvalidArgument, "instance and snapshot.tag are required")
	}
	return g.create(ctx, req.GetInstance(), &startSource{snapshot: req.GetSnapshot()})
}

func (g *Gateway) CancelInstance(ctx context.Context, req *devboxv1.InstanceActionRequest) (*devboxv1.InstanceActionResponse, error) {
	inst := g.get(req.GetInstanceId())
	if inst == nil {
		// Already gone (or never got here): make sure no actor is left behind.
		if rec, err := g.loadRecord(ctx, req.GetInstanceId()); err == nil && rec != nil && rec.Actor != "" {
			_ = g.deps.Actors.DeleteActor(ctx, actors.Ref{Atespace: rec.Atespace, Name: rec.Actor})
		}
		return &devboxv1.InstanceActionResponse{InstanceId: req.GetInstanceId(), Status: devboxv1.InstanceStatus_INSTANCE_STATUS_CANCELLED}, nil
	}
	if err := g.end(ctx, inst, devboxv1.InstanceStatus_INSTANCE_STATUS_CANCELLED, req.GetMessage()); err != nil {
		return nil, status.Errorf(codes.Unavailable, "%v", err)
	}
	return &devboxv1.InstanceActionResponse{InstanceId: inst.ID, Status: devboxv1.InstanceStatus_INSTANCE_STATUS_CANCELLED}, nil
}

func (g *Gateway) SuspendInstance(ctx context.Context, req *devboxv1.InstanceActionRequest) (*devboxv1.InstanceActionResponse, error) {
	inst := g.get(req.GetInstanceId())
	if inst == nil {
		return nil, errNotFound(req.GetInstanceId())
	}
	// Its record may not match its actor until adoption has run: acting on it now could be lost or undone.
	if inst.isAdopting() {
		return nil, errStarting(inst.ID)
	}
	reason := req.GetReason()
	if reason == devboxv1.SuspendReason_SUSPEND_REASON_UNSPECIFIED {
		reason = devboxv1.SuspendReason_SUSPEND_REASON_USER
	}
	st, err := g.suspend(ctx, inst, reason)
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "%v", err)
	}
	return &devboxv1.InstanceActionResponse{InstanceId: inst.ID, Status: st}, nil
}

func (g *Gateway) ResumeInstance(ctx context.Context, req *devboxv1.InstanceActionRequest) (*devboxv1.InstanceActionResponse, error) {
	inst := g.get(req.GetInstanceId())
	if inst == nil {
		return nil, errNotFound(req.GetInstanceId())
	}
	// Its record may not match its actor until adoption has run: acting on it now could be lost or undone.
	if inst.isAdopting() {
		return nil, errStarting(inst.ID)
	}
	st, err := g.resume(ctx, inst)
	if err != nil {
		return nil, err
	}
	return &devboxv1.InstanceActionResponse{InstanceId: inst.ID, Status: st}, nil
}

// RebaseInstance moves an instance to another revision of its runner in the background; the outcome is reported
// with the instance's status.
func (g *Gateway) RebaseInstance(ctx context.Context, req *devboxv1.RebaseInstanceRequest) (*devboxv1.RebaseInstanceResponse, error) {
	inst := g.get(req.GetInstanceId())
	if inst == nil {
		return nil, errNotFound(req.GetInstanceId())
	}
	if inst.request().GetAgentRun() {
		// A move cold-boots the box, which would end the agent run it serves; a run's box lives no longer than the run.
		return nil, statusError(codes.FailedPrecondition, devboxv1.ErrorReason_ERROR_REASON_UNSUPPORTED, "instance %s serves an agent run and isn't moved between revisions", inst.ID)
	}
	rec := inst.record()
	runner, err := g.deps.Runners.Get(ctx, rec.Runner)
	if err != nil {
		return nil, status.Errorf(codes.FailedPrecondition, "%v", err)
	}
	to, err := runner.target(req.GetTargetRevision())
	if err != nil {
		return nil, status.Errorf(codes.FailedPrecondition, "%v", err)
	}
	resp := &devboxv1.RebaseInstanceResponse{InstanceId: inst.ID, Status: rec.status(), TargetRevision: to.revision}
	if rec.TemplateRevision == to.revision {
		resp.Message = "already on this revision"
		return resp, nil
	}
	// Only an unattended move keeps every agent the instance was offered: one a person asked for (its owner's, a
	// forced update's at its deadline) goes ahead, as the docs say.
	var keep []*devboxv1.AgentLaunch
	if req.GetOnlyIfIdle() {
		keep = inst.request().GetAgents()
	}
	if err := runner.movable(rec.TemplateRevision, keep, to); err != nil {
		return nil, statusError(codes.FailedPrecondition, devboxv1.ErrorReason_ERROR_REASON_UNSUPPORTED, "instance %s can't be moved: %v", inst.ID, err)
	}
	switch st := rec.status(); st {
	case devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING, devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED:
	case devboxv1.InstanceStatus_INSTANCE_STATUS_PROVISIONING, devboxv1.InstanceStatus_INSTANCE_STATUS_PENDING,
		devboxv1.InstanceStatus_INSTANCE_STATUS_SNAPSHOTTING:
		return nil, statusError(codes.Unavailable, devboxv1.ErrorReason_ERROR_REASON_INSTANCE_STARTING, "instance %s is %s", inst.ID, st)
	default:
		return nil, status.Errorf(codes.FailedPrecondition, "instance %s is %s", inst.ID, st)
	}
	if req.GetOnlyIfIdle() && inst.inUse() {
		resp.Message = errInUse.Error()
		return resp, nil
	}
	reason, onlyIfIdle := req.GetReason(), req.GetOnlyIfIdle()
	g.goBackground(func(ctx context.Context) { g.rebase(ctx, inst, to, reason, onlyIfIdle) })
	resp.Accepted = true
	return resp, nil
}

func (g *Gateway) SnapshotInstance(_ context.Context, req *devboxv1.SnapshotInstanceRequest) (*devboxv1.SnapshotInstanceResponse, error) {
	inst := g.get(req.GetInstanceId())
	if inst == nil {
		return nil, errNotFound(req.GetInstanceId())
	}
	for _, launch := range inst.request().GetAgents() {
		if launch.GetAgent() == devboxv1.AgentType_AGENT_TYPE_AGY && (launch.GetBilling() == devboxv1.BillingMode_BILLING_MODE_SUBSCRIPTION || launch.GetBilling() == devboxv1.BillingMode_BILLING_MODE_API_KEY) {
			return nil, status.Error(codes.FailedPrecondition, "personal Antigravity instances cannot be snapshotted")
		}
	}
	if req.GetSnapshotId() == "" {
		return nil, status.Error(codes.InvalidArgument, "snapshot_id is required")
	}
	switch st := inst.status(); st {
	case devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING, devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED,
		devboxv1.InstanceStatus_INSTANCE_STATUS_SNAPSHOTTING:
	default:
		return nil, status.Errorf(codes.FailedPrecondition, "instance %s is %s", inst.ID, st)
	}
	g.goBackground(func(ctx context.Context) { g.snapshot(ctx, inst, req) })
	return &devboxv1.SnapshotInstanceResponse{SnapshotId: req.GetSnapshotId(), Accepted: true}, nil
}

func (g *Gateway) DeleteSnapshot(ctx context.Context, req *devboxv1.DeleteSnapshotRequest) (*devboxv1.DeleteSnapshotResponse, error) {
	tag := req.GetSnapshot().GetTag()
	if tag == "" {
		return nil, status.Error(codes.InvalidArgument, "snapshot.tag is required")
	}
	ref := actors.ParseRef(tag, "")
	if ref.Atespace == "" {
		return nil, status.Errorf(codes.InvalidArgument, "snapshot tag %q must be <atespace>/<name>", tag)
	}
	// The seed goes first, so a deleted tag never leaves its home behind.
	if g.deps.Seeds != nil {
		if err := g.deps.Seeds.DeleteSeed(ctx, SnapshotSeedID(ref)); err != nil {
			return nil, status.Errorf(codes.Unavailable, "deleting the home of snapshot %s: %v", ref, err)
		}
	}
	if err := g.deps.Actors.DeleteTag(ctx, ref); err != nil {
		if substrate.IsNotFound(err) {
			return &devboxv1.DeleteSnapshotResponse{Deleted: false}, nil
		}
		return nil, status.Errorf(codes.Unavailable, "deleting tag %s: %v", ref, err)
	}
	return &devboxv1.DeleteSnapshotResponse{Deleted: true}, nil
}

func (g *Gateway) SetAgentBilling(ctx context.Context, req *devboxv1.SetAgentBillingRequest) (*devboxv1.SetAgentBillingResponse, error) {
	if req.GetAgent().GetAgent() == devboxv1.AgentType_AGENT_TYPE_AGY {
		return nil, status.Error(codes.FailedPrecondition, "choose Antigravity billing when creating the instance")
	}
	inst := g.get(req.GetInstanceId())
	if inst == nil {
		return nil, errNotFound(req.GetInstanceId())
	}
	inst.updateRequest(func(r *devboxv1.CreateInstanceRequest) {
		r.Agents = slices.DeleteFunc(r.Agents, func(a *devboxv1.AgentLaunch) bool { return a.GetAgent() == req.GetAgent().GetAgent() })
		r.Agents = append(r.Agents, req.GetAgent())
	})
	if err := g.save(ctx, inst); err != nil {
		return nil, errRecord(err)
	}
	// Billing selects the AI proxy or subscription rules, so the egress policy changes with it.
	if err := g.applyEgress(ctx, inst); err != nil {
		return nil, status.Errorf(codes.Unavailable, "%v", err)
	}
	if inst.status() != devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING {
		return &devboxv1.SetAgentBillingResponse{}, nil
	}
	return g.deps.Router.Daemon(inst.ActorID()).SetAgentBilling(ctx, req)
}

// SetConsoleSignIn records whether a console sign-in made inside the box may reach console as itself, and
// re-applies the egress policy, which stops (or resumes) replacing Authorization on the console host.
func (g *Gateway) SetConsoleSignIn(ctx context.Context, req *devboxv1.SetConsoleSignInRequest) (*devboxv1.SetConsoleSignInResponse, error) {
	inst := g.get(req.GetInstanceId())
	if inst == nil {
		return nil, errNotFound(req.GetInstanceId())
	}
	inst.updateRequest(func(r *devboxv1.CreateInstanceRequest) {
		r.ConsoleSignIn = req.GetEnabled()
	})
	if err := g.save(ctx, inst); err != nil {
		return nil, errRecord(err)
	}
	if err := g.applyEgress(ctx, inst); err != nil {
		return nil, status.Errorf(codes.Unavailable, "%v", err)
	}
	return &devboxv1.SetConsoleSignInResponse{}, nil
}

// ---- threads and turns ----

func (g *Gateway) CreateThread(ctx context.Context, req *devboxv1.CreateThreadRequest) (*devboxv1.ThreadResponse, error) {
	_, d, err := g.running(ctx, req.GetInstanceId(), req.GetResumeIfSuspended())
	if err != nil {
		return nil, err
	}
	return d.CreateThread(ctx, req)
}

func (g *Gateway) ListThreads(ctx context.Context, req *devboxv1.ListThreadsRequest) (*devboxv1.ListThreadsResponse, error) {
	_, d, err := g.running(ctx, req.GetInstanceId(), false)
	if err != nil {
		return nil, err
	}
	return d.ListThreads(ctx, req)
}

func (g *Gateway) ImportThread(ctx context.Context, req *devboxv1.ImportThreadRequest) (*devboxv1.ThreadResponse, error) {
	_, d, err := g.running(ctx, req.GetInstanceId(), req.GetResumeIfSuspended())
	if err != nil {
		return nil, err
	}
	return d.ImportThread(ctx, req)
}

func (g *Gateway) SeedAgentSession(ctx context.Context, req *devboxv1.SeedAgentSessionRequest) (*devboxv1.SeedAgentSessionResponse, error) {
	_, d, err := g.running(ctx, req.GetInstanceId(), false)
	if err != nil {
		return nil, err
	}
	archive := req.GetSessionArchive()
	if len(archive) == 0 {
		archive, err = sessionarchive.DownloadSessionArchive(ctx, req.GetSessionUrl())
		if err != nil {
			return nil, status.Errorf(codes.FailedPrecondition, "download session archive: %v", err)
		}
	}
	return d.SeedAgentSession(ctx, &devboxv1.SeedAgentSessionRequest{
		InstanceId:     req.GetInstanceId(),
		Agent:          req.GetAgent(),
		Cwd:            req.GetCwd(),
		SessionArchive: archive,
	})
}

func (g *Gateway) ResumeThread(ctx context.Context, req *devboxv1.ResumeThreadRequest) (*devboxv1.ThreadResponse, error) {
	_, d, err := g.running(ctx, req.GetThread().GetInstanceId(), req.GetResumeIfSuspended())
	if err != nil {
		return nil, err
	}
	return d.ResumeThread(ctx, req)
}

func (g *Gateway) CloseThread(ctx context.Context, req *devboxv1.ThreadActionRequest) (*devboxv1.ThreadResponse, error) {
	_, d, err := g.running(ctx, req.GetThread().GetInstanceId(), req.GetResumeIfSuspended())
	if err != nil {
		return nil, err
	}
	return d.CloseThread(ctx, req)
}

func (g *Gateway) DeleteThread(ctx context.Context, req *devboxv1.ThreadActionRequest) (*devboxv1.DeleteThreadResponse, error) {
	_, d, err := g.running(ctx, req.GetThread().GetInstanceId(), req.GetResumeIfSuspended())
	if err != nil {
		return nil, err
	}
	return d.DeleteThread(ctx, req)
}

func (g *Gateway) ForkThread(ctx context.Context, req *devboxv1.ForkThreadRequest) (*devboxv1.ThreadResponse, error) {
	_, d, err := g.running(ctx, req.GetThread().GetInstanceId(), req.GetResumeIfSuspended())
	if err != nil {
		return nil, err
	}
	return d.ForkThread(ctx, req)
}

func (g *Gateway) Prompt(ctx context.Context, req *devboxv1.PromptRequest) (*devboxv1.PromptResponse, error) {
	_, d, err := g.running(ctx, req.GetThread().GetInstanceId(), req.GetResumeIfSuspended())
	if err != nil {
		return nil, err
	}
	return d.Prompt(ctx, req)
}

func (g *Gateway) CancelPrompt(ctx context.Context, req *devboxv1.CancelPromptRequest) (*devboxv1.CancelPromptResponse, error) {
	inst, d, err := g.running(ctx, req.GetThread().GetInstanceId(), false)
	if err != nil {
		if inst != nil && inst.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED {
			// Nothing runs in a suspended box.
			return &devboxv1.CancelPromptResponse{Cancelled: false}, nil
		}
		return nil, err
	}
	return d.CancelPrompt(ctx, req)
}

func (g *Gateway) UpdateQueuedPrompt(ctx context.Context, req *devboxv1.UpdateQueuedPromptRequest) (*devboxv1.UpdateQueuedPromptResponse, error) {
	_, d, err := g.running(ctx, req.GetThread().GetInstanceId(), false)
	if err != nil {
		return nil, err
	}
	return d.UpdateQueuedPrompt(ctx, req)
}

func (g *Gateway) SetThreadConfigOption(ctx context.Context, req *devboxv1.SetThreadConfigOptionRequest) (*devboxv1.SetThreadConfigOptionResponse, error) {
	_, d, err := g.running(ctx, req.GetThread().GetInstanceId(), req.GetResumeIfSuspended())
	if err != nil {
		return nil, err
	}
	return d.SetThreadConfigOption(ctx, req)
}

func (g *Gateway) RespondInteraction(ctx context.Context, req *devboxv1.RespondInteractionRequest) (*devboxv1.RespondInteractionResponse, error) {
	_, d, err := g.running(ctx, req.GetInstanceId(), req.GetResumeIfSuspended())
	if err != nil {
		return nil, err
	}
	return d.RespondInteraction(ctx, req)
}

func (g *Gateway) ListCommands(ctx context.Context, req *devboxv1.ListCommandsRequest) (*devboxv1.ListCommandsResponse, error) {
	_, d, err := g.running(ctx, req.GetThread().GetInstanceId(), false)
	if err != nil {
		return nil, err
	}
	return d.ListCommands(ctx, req)
}

// ---- workspace and files ----

func (g *Gateway) AddRepository(ctx context.Context, req *devboxv1.AddRepositoryRequest) (*devboxv1.AddRepositoryResponse, error) {
	_, d, err := g.running(ctx, req.GetInstanceId(), false)
	if err != nil {
		return nil, err
	}
	return d.AddRepository(ctx, req)
}

func (g *Gateway) ListRepositories(ctx context.Context, req *devboxv1.ListRepositoriesRequest) (*devboxv1.ListRepositoriesResponse, error) {
	inst, d, err := g.running(ctx, req.GetInstanceId(), false)
	if err != nil {
		return nil, err
	}
	if inst.request().GetAgentRun() {
		health, err := d.Health(ctx, &devboxv1.HealthRequest{})
		if err != nil {
			return nil, err
		}
		if !health.GetReady() {
			return nil, errStarting(req.GetInstanceId())
		}
		if health.GetStatus() == "degraded" {
			return nil, status.Error(codes.FailedPrecondition, "the managed devbox workspace failed to hydrate")
		}
	}
	return d.ListRepositories(ctx, req)
}

func (g *Gateway) ListFiles(ctx context.Context, req *devboxv1.ListFilesRequest) (*devboxv1.ListFilesResponse, error) {
	_, d, err := g.running(ctx, req.GetInstanceId(), false)
	if err != nil {
		return nil, err
	}
	return d.ListFiles(ctx, req)
}

func (g *Gateway) ReadFile(ctx context.Context, req *devboxv1.ReadFileRequest) (*devboxv1.ReadFileResponse, error) {
	_, d, err := g.running(ctx, req.GetInstanceId(), false)
	if err != nil {
		return nil, err
	}
	return d.ReadFile(ctx, req)
}

func (g *Gateway) ListPlans(ctx context.Context, req *devboxv1.ListPlansRequest) (*devboxv1.ListPlansResponse, error) {
	_, d, err := g.running(ctx, req.GetInstanceId(), false)
	if err != nil {
		return nil, err
	}
	return d.ListPlans(ctx, req)
}

func (g *Gateway) WriteFile(ctx context.Context, req *devboxv1.WriteFileRequest) (*devboxv1.WriteFileResponse, error) {
	_, d, err := g.running(ctx, req.GetInstanceId(), false)
	if err != nil {
		return nil, err
	}
	return d.WriteFile(ctx, req)
}

func (g *Gateway) GetChanges(ctx context.Context, req *devboxv1.GetChangesRequest) (*devboxv1.GetChangesResponse, error) {
	_, d, err := g.running(ctx, req.GetInstanceId(), false)
	if err != nil {
		return nil, err
	}
	return d.GetChanges(ctx, req)
}

func (g *Gateway) GetBranchDiffStat(ctx context.Context, req *devboxv1.BranchDiffStatRequest) (*devboxv1.BranchDiffStatResponse, error) {
	_, d, err := g.running(ctx, req.GetInstanceId(), false)
	if err != nil {
		return nil, err
	}
	return d.GetBranchDiffStat(ctx, req)
}

func (g *Gateway) PreparePullRequest(ctx context.Context, req *devboxv1.PreparePullRequestRequest) (*devboxv1.PreparePullRequestResponse, error) {
	_, d, err := g.running(ctx, req.GetInstanceId(), false)
	if err != nil {
		return nil, err
	}
	return d.PreparePullRequest(ctx, req)
}

// ---- history (served by the box) ----

func (g *Gateway) GetTimeline(ctx context.Context, req *devboxv1.GetTimelineRequest) (*devboxv1.GetTimelineResponse, error) {
	if req.GetInstanceId() == "" || req.GetSessionId() == "" {
		return nil, status.Error(codes.InvalidArgument, "instance_id and session_id are required")
	}
	_, d, err := g.running(ctx, req.GetInstanceId(), req.GetResumeIfSuspended())
	if err != nil {
		return nil, err
	}
	return d.GetTimeline(ctx, req)
}

func (g *Gateway) GetSessions(ctx context.Context, req *devboxv1.GetSessionsRequest) (*devboxv1.GetSessionsResponse, error) {
	_, d, err := g.running(ctx, req.GetInstanceId(), false)
	if err != nil {
		return nil, err
	}
	return d.GetSessions(ctx, req)
}

// ---- leases ----

func (g *Gateway) SetInstanceLeases(ctx context.Context, req *devboxv1.SetInstanceLeasesRequest) (*devboxv1.SetInstanceLeasesResponse, error) {
	inst := g.get(req.GetInstanceId())
	if inst == nil {
		return nil, errNotFound(req.GetInstanceId())
	}
	maxDeferral := policyDuration(inst.idlePolicy(), (*devboxv1.IdlePolicy).GetMaxDeferral)
	now := g.now()

	inst.mu.Lock()
	if req.GetGeneration() != 0 && req.GetGeneration() < inst.leaseGen {
		resp := &devboxv1.SetInstanceLeasesResponse{Leases: cloneLeases(inst.leases), Idle: inst.idle}
		inst.mu.Unlock()
		return resp, nil
	}
	leases := cloneLeases(req.GetLeases())
	for _, l := range leases {
		if l.GetKind() == devboxv1.LeaseKind_LEASE_KIND_DEFERRAL && l.GetExpiresAt() != nil {
			if limit := now.Add(maxDeferral); l.GetExpiresAt().AsTime().After(limit) {
				if l.RequestedUntil == nil {
					l.RequestedUntil = l.ExpiresAt
				}
				l.ExpiresAt = timestamppb.New(limit)
			}
		}
	}
	inst.leases = leases
	inst.leaseGen = req.GetGeneration()
	running := inst.rec.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING
	idle := inst.idle
	inst.mu.Unlock()

	kept := &devboxv1.SetInstanceLeasesResponse{Leases: leases, Idle: idle}
	if !running {
		return kept, nil
	}
	// A relay through the router resumes a suspended actor, so it never runs alongside a lifecycle operation: one
	// that raced a suspend would wake the instance right after it. While one runs, the relay waits for it in the
	// background, and is dropped if the instance stopped or newer leases came.
	if !inst.op.TryLock() {
		g.goBackground(func(ctx context.Context) {
			inst.op.Lock()
			defer inst.op.Unlock()
			g.relayLeases(ctx, inst, req.GetGeneration())
		})
		return kept, nil
	}
	defer inst.op.Unlock()
	if resp := g.relayLeases(ctx, inst, req.GetGeneration()); resp != nil {
		return resp, nil
	}
	return kept, nil
}

// relayLeasesTimeout bounds a relay, which holds the instance's lifecycle lock.
const relayLeasesTimeout = 5 * time.Second

// relayLeases hands a running instance's current leases to its daemon and returns its answer, or nil when the
// instance isn't running, a newer generation replaced the one being relayed or the daemon didn't answer: it gets
// them on its next Initialize. The caller holds inst.op.
func (g *Gateway) relayLeases(ctx context.Context, inst *Instance, generation uint64) *devboxv1.SetInstanceLeasesResponse {
	inst.mu.Lock()
	current := inst.rec.status() == devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING && inst.leaseGen == generation
	actor, leases := inst.rec.ActorID(), cloneLeases(inst.leases)
	inst.mu.Unlock()
	if !current {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, relayLeasesTimeout)
	defer cancel()
	resp, err := g.deps.Router.Daemon(actor).SetLeases(ctx, &devboxv1.SetInstanceLeasesRequest{
		InstanceId: inst.ID,
		Leases:     leases,
		Generation: generation,
	})
	if err != nil {
		g.log.V(1).Info("relaying leases failed; the daemon gets them on the next Initialize", "instance", inst.ID, "error", err.Error())
		return nil
	}
	if resp.GetIdle() != nil {
		inst.mu.Lock()
		inst.idle = resp.GetIdle()
		inst.mu.Unlock()
	}
	return resp
}

// ---- egress ----

// Persist loss of repository provenance before egress can see a wider policy.
func (g *Gateway) updateRepositoryAllowlist(ctx context.Context, inst *Instance, allowed []string) error {
	inst.saving.Lock()
	defer inst.saving.Unlock()
	inst.mu.Lock()
	defer inst.mu.Unlock()
	if inst.req.GetAgentRun() {
		return nil
	}
	req := proto.CloneOf(inst.req)
	req.AllowedRepositories = allowed
	rec := inst.rec
	if len(allowed) != 1 || !gitremote.SameRepository(rec.RepositoryScope, allowed[0]) {
		rec.RepositoryScope = ""
	}
	rec.setRequest(req)
	if err := g.persist(ctx, &rec); err != nil {
		return err
	}
	inst.req, inst.rec = req, rec
	return nil
}

func (g *Gateway) InvalidateAllowlist(ctx context.Context, req *devboxv1.InvalidateAllowlistRequest) (*devboxv1.InvalidateAllowlistResponse, error) {
	var updated int32
	for _, inst := range g.list() {
		rec := inst.record()
		if req.GetInstanceId() != "" && rec.InstanceID != req.GetInstanceId() {
			continue
		}
		if req.GetDevboxId() != "" && rec.DevboxID != req.GetDevboxId() {
			continue
		}
		if req.GetInstanceId() == "" && req.GetDevboxId() == "" {
			continue
		}
		if req.GetAllowedRepositories() != nil {
			if err := g.updateRepositoryAllowlist(ctx, inst, req.GetAllowedRepositories()); err != nil {
				return nil, status.Errorf(codes.Unavailable, "persisting repository allowlist: %v", err)
			}
		}
		if rs, ok := g.deps.Runners.(interface{ Invalidate(string) }); ok {
			rs.Invalidate(rec.Runner)
		}
		if runner, err := g.deps.Runners.Get(ctx, rec.Runner); err == nil {
			inst.mu.Lock()
			inst.runner = runner
			inst.mu.Unlock()
		}
		if !terminal(inst.status()) {
			if err := g.applyEgress(ctx, inst); err != nil {
				g.log.Error(err, "re-applying egress policy", "instance", inst.ID)
				continue
			}
		}
		updated++
	}
	return &devboxv1.InvalidateAllowlistResponse{InstancesUpdated: updated}, nil
}
