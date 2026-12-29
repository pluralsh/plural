package block

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"golang.org/x/sync/errgroup"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	storagev1 "k8s.io/api/storage/v1"
	"k8s.io/apimachinery/pkg/util/rand"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Spare disks. A new home's disk takes about 10s to create from its seed's snapshot, attach, and show up on the node:
// most of a new box's start. So the controller keeps Controller.Spares disks of each runner's current seed attached
// to each node that runs the runner's workers, and gives one to the next new home there instead of creating its disk.
// Spares are ordinary disks, made and attached by the same calls as any home's, so they work with any provider.
//
// A spare belongs to its record until a volume takes it, and to the volume from then on. The two records can't change
// together, so claimSpare marks the spare claimed, then records the disk on the volume, then deletes the spare's
// record, and a spare's disk is only ever deleted once no volume names it (see dropSpareLocked).

// AnnotationSpares names, on a runner's StorageClass, what its next new home starts from and where it can run: a
// SpareHomes in JSON. The operator keeps it on the class of the revision new instances start from.
const AnnotationSpares = "block.devbox.plural.sh/spares"

// SpareHomes is the value of AnnotationSpares.
type SpareHomes struct {
	Seed string `json:"seed"`
	// WorkerPools are the namespace/name of the Substrate WorkerPools new instances run on.
	WorkerPools []string `json:"workerPools"`
}

// SparePlan is the new home a runner's next instance asks for.
type SparePlan struct {
	SpareHomes
	Group         string
	Params        map[string]string
	CapacityBytes int64
}

// SparePlans reports every runner's plan.
type SparePlans func(ctx context.Context) ([]SparePlan, error)

// KubeSparePlans reads the plans off this driver's StorageClasses.
func KubeSparePlans(c client.Reader) SparePlans {
	return func(ctx context.Context) ([]SparePlan, error) {
		var list storagev1.StorageClassList
		if err := c.List(ctx, &list); err != nil {
			return nil, fmt.Errorf("listing StorageClasses: %w", err)
		}
		var plans []SparePlan
		for _, sc := range list.Items {
			value := sc.Annotations[AnnotationSpares]
			if sc.Provisioner != DriverName || value == "" {
				continue
			}
			plan := SparePlan{Group: sc.Parameters[ParamGroup], Params: upstreamParams(sc.Parameters)}
			if err := json.Unmarshal([]byte(value), &plan.SpareHomes); err != nil {
				return nil, fmt.Errorf("reading %s of StorageClass %s: %w", AnnotationSpares, sc.Name, err)
			}
			size, err := strconv.ParseInt(sc.Parameters[ParamSize], 10, 64)
			if err != nil {
				return nil, fmt.Errorf("reading the size of StorageClass %s: %w", sc.Name, err)
			}
			plan.CapacityBytes = size
			plans = append(plans, plan)
		}
		return plans, nil
	}
}

// SpareRecord is a disk made ahead of the home that will take it.
type SpareRecord struct {
	// Name is the disk's.
	Name          string            `json:"name"`
	Node          string            `json:"node"`
	SnapshotID    string            `json:"snapshotID"`
	Params        map[string]string `json:"params,omitempty"`
	RawDevice     bool              `json:"rawDevice,omitempty"`
	CapacityBytes int64             `json:"capacityBytes"`
	// Ready is set once the disk is attached to Node.
	Ready bool `json:"ready,omitempty"`
	// ClaimedBy is the volume taking the disk. It's only seen on a record whose claim was cut short.
	ClaimedBy string `json:"claimedBy,omitempty"`
}

// fits reports whether the disk is the one a volume would be created with.
func (s *SpareRecord) fits(snapshot string, params map[string]string, raw bool, capacity int64) bool {
	return s.SnapshotID == snapshot && s.RawDevice == raw && s.CapacityBytes >= capacity && maps.Equal(s.Params, params)
}

// claimSpare gives the volume, which has no disk yet, a spare attached to node, and reports whether there was one.
// It never waits: a spare another call holds is skipped. Holds the volume's lock.
func (c *Controller) claimSpare(ctx context.Context, rec *VolumeRecord, node string) (bool, error) {
	if c.Spares <= 0 || rec.SnapshotID == "" {
		return false, nil
	}
	spares, err := c.Store.ListSpares(ctx)
	if err != nil {
		c.Log.Error(err, "listing spare disks", "volume", rec.Name)
		return false, nil
	}
	// One this volume claimed before the claim was cut short goes first.
	slices.SortStableFunc(spares, func(a, b *SpareRecord) int {
		mine := func(s *SpareRecord) int {
			if s.ClaimedBy == rec.Name {
				return 0
			}
			return 1
		}
		return mine(a) - mine(b)
	})
	for _, s := range spares {
		if s.Node != node {
			continue
		}
		claimed, err := c.claimSpareNamed(ctx, rec, node, s.Name)
		if claimed || err != nil {
			return claimed, err
		}
	}
	return false, nil
}

func (c *Controller) claimSpareNamed(ctx context.Context, rec *VolumeRecord, node, name string) (bool, error) {
	unlock, ok := c.spares.tryLock(name)
	if !ok {
		return false, nil
	}
	defer unlock()
	s, err := c.Store.GetSpare(ctx, name)
	if err != nil {
		c.Log.Error(err, "reading a spare disk", "disk", name)
		return false, nil
	}
	if s == nil || !s.Ready || s.Node != node || (s.ClaimedBy != "" && s.ClaimedBy != rec.Name) ||
		!s.fits(rec.SnapshotID, rec.Params, rec.RawDevice, rec.CapacityBytes) {
		return false, nil
	}
	if s.ClaimedBy == "" {
		s.ClaimedBy = rec.Name
		if err := c.Store.PutSpare(ctx, s); err != nil {
			c.Log.Error(err, "claiming a spare disk", "volume", rec.Name, "disk", name)
			return false, nil
		}
	}
	// An earlier attach may have given up on a disk of the volume's own while it was being provisioned.
	rec.Garbage = append(rec.Garbage, Garbage{Disk: diskName(rec.Name, rec.Generation)})
	rec.DiskID, rec.CapacityBytes, rec.Node, rec.DetachAt = s.Name, s.CapacityBytes, node, time.Time{}
	if err := c.Store.PutVolume(ctx, rec); err != nil {
		// It may have been written all the same, so the spare stays claimed by this volume, whose next attach takes it.
		return false, status.Errorf(codes.Internal, "recording the disk of volume %s: %v", rec.Name, err)
	}
	if err := c.Store.DeleteSpare(ctx, name); err != nil {
		c.Log.Error(err, "deleting the record of a claimed spare disk; the next pass does", "disk", name)
	}
	c.Log.Info("took spare disk", "volume", rec.Name, "disk", name, "node", node, "snapshot", rec.SnapshotID)
	return true, nil
}

// kickSpares makes RunSpares replace a spare without waiting for its interval.
func (c *Controller) kickSpares() {
	select {
	case c.spareKicks() <- struct{}{}:
	default:
	}
}

func (c *Controller) spareKicks() chan struct{} {
	c.kickOnce.Do(func() { c.kicks = make(chan struct{}, 1) })
	return c.kicks
}

// RunSpares keeps spare disks every interval, and as soon as one is taken, until ctx ends.
func (c *Controller) RunSpares(ctx context.Context, plans SparePlans, interval time.Duration) error {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		case <-c.spareKicks():
		}
		if c.Ready() != nil {
			continue
		}
		if err := c.ReconcileSpares(ctx, plans); err != nil && ctx.Err() == nil {
			c.Log.Error(err, "keeping spare disks")
		}
	}
}

// spareJobs is how many spares are made or deleted at once, so a node that can't attach disks doesn't hold up others.
const spareJobs = 4

// ReconcileSpares makes the spares missing from nodes and deletes those no longer wanted: of a seed that isn't
// current, or on a node without the runner's workers. A failure to read what's wanted deletes nothing.
func (c *Controller) ReconcileSpares(ctx context.Context, plans SparePlans) error {
	type want struct {
		SpareRecord
		missing int
	}
	var wants []*want
	if c.Spares > 0 {
		list, err := plans(ctx)
		if err != nil {
			return err
		}
		for _, p := range list {
			seed, err := c.Store.GetSeed(ctx, p.Seed)
			if err != nil {
				return fmt.Errorf("reading seed %s: %w", p.Seed, err)
			}
			if !seed.captured() || seed.Group != p.Group {
				continue
			}
			capacity := p.CapacityBytes
			if c.GroupSize != nil {
				size, err := c.GroupSize(ctx, p.Group)
				if err != nil {
					return err
				}
				capacity = max(capacity, size)
			}
			nodes := map[string]bool{}
			for _, pool := range p.WorkerPools {
				on, err := c.Disks.WorkerNodes(ctx, pool)
				if err != nil {
					return err
				}
				for _, n := range on {
					nodes[n] = true
				}
			}
			for _, n := range slices.Sorted(maps.Keys(nodes)) {
				wants = append(wants, &want{missing: c.Spares, SpareRecord: SpareRecord{
					Node: n, SnapshotID: seed.SnapshotID, Params: p.Params, RawDevice: seed.RawDevice, CapacityBytes: capacity,
				}})
			}
		}
	}

	spares, err := c.Store.ListSpares(ctx)
	if err != nil {
		return fmt.Errorf("listing spare disks: %w", err)
	}
	var jobs []func() error
	for _, s := range spares {
		i := slices.IndexFunc(wants, func(w *want) bool {
			return w.missing > 0 && w.Node == s.Node && s.fits(w.SnapshotID, w.Params, w.RawDevice, w.CapacityBytes)
		})
		switch {
		case s.ClaimedBy != "" || i < 0:
			jobs = append(jobs, func() error { return c.dropSpare(ctx, s.Name) })
		default:
			wants[i].missing--
			if !s.Ready {
				jobs = append(jobs, func() error { return c.makeSpare(ctx, s.Name) })
			}
		}
	}
	for _, w := range wants {
		if w.missing == 0 {
			continue
		}
		jobs = append(jobs, func() error {
			for range w.missing {
				// Spares the disk being created for nothing; attachSpare decides.
				if free, err := c.Disks.Free(ctx, w.Node); err != nil || !roomForSpare(free) {
					return err
				}
				s := w.SpareRecord
				s.Name = "devbox-spare-" + rand.String(10)
				if err := c.Store.PutSpare(ctx, &s); err != nil {
					return fmt.Errorf("recording spare disk %s: %w", s.Name, err)
				}
				if err := c.makeSpare(ctx, s.Name); err != nil {
					return err
				}
			}
			return nil
		})
	}

	errs := make([]error, len(jobs))
	var g errgroup.Group
	g.SetLimit(spareJobs)
	for i, job := range jobs {
		g.Go(func() error { errs[i] = job(); return nil })
	}
	_ = g.Wait()
	return errors.Join(errs...)
}

// roomForSpare is whether a node with free attach slots left can take a spare: the last one is a box's, which would
// only have to detach the spare again. A negative free is a node without a limit.
func roomForSpare(free int) bool { return free < 0 || free >= 2 }

// attachSpare attaches a created spare unless that would leave its node no attach slot for a box, and reports whether
// it did. Spares of one node take turns, since each only shows in the node's free slots once it's attached. One an
// earlier try already attached holds a slot itself, which is as good as free to it. Holds the spare's lock.
func (c *Controller) attachSpare(ctx context.Context, name, node string) (bool, error) {
	defer c.spareNodes.lock(node)()
	free, err := c.Disks.Free(ctx, node)
	if err != nil {
		return false, err
	}
	if free >= 0 {
		attached, err := c.Disks.Attached(ctx, name, node)
		if err != nil {
			return false, err
		}
		if attached {
			free++
		}
	}
	if !roomForSpare(free) {
		return false, nil
	}
	_, err = c.Disks.Attach(ctx, name, node)
	return err == nil, err
}

// makeSpare creates and attaches a recorded spare, picking up where an earlier try stopped, and drops it when its node
// has no attach slot to spare any more.
func (c *Controller) makeSpare(ctx context.Context, name string) error {
	defer c.spares.lock(name)()
	s, err := c.Store.GetSpare(ctx, name)
	if err != nil || s == nil || s.Ready || s.ClaimedBy != "" {
		return err
	}
	size, err := c.Disks.Create(ctx, name, DiskSpec{CapacityBytes: s.CapacityBytes, Params: s.Params, Node: s.Node, Snapshot: s.SnapshotID, RawDevice: s.RawDevice})
	if err != nil {
		return fmt.Errorf("creating spare disk %s: %w", name, err)
	}
	attached, err := c.attachSpare(ctx, name, s.Node)
	if err != nil {
		return fmt.Errorf("attaching spare disk %s: %w", name, err)
	}
	if !attached {
		_, err := c.dropSpareLocked(ctx, name, false)
		return err
	}
	s.CapacityBytes, s.Ready = max(s.CapacityBytes, size), true
	if err := c.Store.PutSpare(ctx, s); err != nil {
		return fmt.Errorf("recording spare disk %s: %w", name, err)
	}
	c.Log.Info("attached spare disk", "disk", name, "node", s.Node, "snapshot", s.SnapshotID)
	return nil
}

// dropSpare deletes a spare that isn't wanted, or finishes a claim that was cut short.
func (c *Controller) dropSpare(ctx context.Context, name string) error {
	unlock, ok := c.spares.tryLock(name)
	if !ok {
		return nil
	}
	defer unlock()
	_, err := c.dropSpareLocked(ctx, name, false)
	return err
}

// dropSpareLocked deletes a spare's disk and record, detaching the disk first when detach is set, and reports whether
// it deleted the disk. A disk some volume names is that volume's home, so only the spare's record goes. One claimed by
// a volume that has no disk yet is left alone, since that volume's record may still be about to name it. Holds the
// spare's lock, without which no volume can take it.
func (c *Controller) dropSpareLocked(ctx context.Context, name string, detach bool) (bool, error) {
	s, err := c.Store.GetSpare(ctx, name)
	if err != nil || s == nil {
		return false, err
	}
	volumes, err := c.Store.ListVolumes(ctx)
	if err != nil {
		return false, fmt.Errorf("listing volumes: %w", err)
	}
	taken := false
	for _, v := range volumes {
		if v.DiskID == name {
			taken = true
		}
		if s.ClaimedBy != "" && v.Name == s.ClaimedBy && v.DiskID == "" {
			return false, nil
		}
	}
	if !taken {
		if detach {
			if err := c.Disks.Detach(ctx, name, s.Node); err != nil {
				return false, fmt.Errorf("detaching spare disk %s: %w", name, err)
			}
		}
		if err := c.Disks.Delete(ctx, name); err != nil {
			return false, fmt.Errorf("deleting spare disk %s: %w", name, err)
		}
	}
	if err := c.Store.DeleteSpare(ctx, name); err != nil {
		return false, fmt.Errorf("deleting the record of spare disk %s: %w", name, err)
	}
	c.Log.Info("dropped spare disk", "disk", name, "node", s.Node, "taken", taken)
	return !taken, nil
}

// dropSpareOn detaches a spare from node to free its attach slot, and reports whether it did.
func (c *Controller) dropSpareOn(ctx context.Context, node string) bool {
	spares, err := c.Store.ListSpares(ctx)
	if err != nil {
		c.Log.Error(err, "listing spare disks on the node", "node", node)
		return false
	}
	for _, s := range spares {
		if s.Node != node || s.ClaimedBy != "" || !s.Ready {
			continue
		}
		unlock, ok := c.spares.tryLock(s.Name)
		if !ok {
			continue
		}
		dropped, err := c.dropSpareLocked(ctx, s.Name, true)
		unlock()
		if err != nil {
			c.Log.Error(err, "dropping a spare disk to make room", "disk", s.Name, "node", node)
		}
		if dropped {
			return true
		}
	}
	return false
}
