package controller

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/substrate"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/substrate/ateapi"
)

// instanceRecord is the part of a gateway instance record the drain reads (core.Record).
type instanceRecord struct {
	Atespace string `json:"atespace"`
	Actor    string `json:"actor"`
	Status   string `json:"status"`
}

// drainBlockers returns the running actors a runner delete waits for. Warm actors hold no instance, and an actor
// whose gateway record says its instance ended is one the gateway gave up on, so neither counts. Every other running
// actor does, including one without a record: a lost or relabelled ConfigMap mustn't let the drain delete a devbox
// that still runs. Records are ConfigMaps, so they answer while the gateway is down or rolling out. When they
// can't be read, every running actor counts. The drain timeout bounds the wait either way.
func (r *DevboxRunnerReconciler) drainBlockers(ctx context.Context, atespace string, actors []*ateapi.Actor) []*ateapi.Actor {
	running := lo.Filter(runningActors(actors), func(a *ateapi.Actor, _ int) bool {
		return !substrate.IsWarmActor(a.GetMetadata().GetName())
	})
	if len(running) == 0 {
		return nil
	}

	var list corev1.ConfigMapList
	if err := r.APIReader.List(ctx, &list, client.InNamespace(r.Config.OperatorNamespace),
		client.MatchingLabels{devboxv1.InstanceRecordLabel: "true"}); err != nil {
		log.FromContext(ctx).Error(err, "listing devbox instance records, waiting for every running actor")
		return running
	}
	ended := map[string]bool{}
	for _, cm := range list.Items {
		rec := instanceRecord{}
		if err := json.Unmarshal([]byte(cm.Data[devboxv1.InstanceRecordKey]), &rec); err != nil {
			continue // unreadable, so its actor still counts
		}
		// The gateway names the record after the actor's instance: dbx-<id> has record devbox-instance-<id>.
		named := "dbx-" + strings.TrimPrefix(cm.Name, "devbox-instance-")
		if rec.Atespace == atespace && (rec.Actor == "" || rec.Actor == named) &&
			devboxv1.TerminalInstanceStatus(devboxv1.InstanceStatus(devboxv1.InstanceStatus_value[rec.Status])) {
			ended[named] = true
		}
	}
	return lo.Filter(running, func(a *ateapi.Actor, _ int) bool { return !ended[a.GetMetadata().GetName()] })
}
