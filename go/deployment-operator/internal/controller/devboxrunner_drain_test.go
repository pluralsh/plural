package controller

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	. "github.com/onsi/gomega"
	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/pluralsh/plural/go/deployment-operator/api/v1alpha1"
	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/substrate/ateapi"
)

// instanceRecordConfigMap is a gateway instance record as core.KubeRecords writes it.
func instanceRecordConfigMap(namespace, id, atespace string, status devboxv1.InstanceStatus) *corev1.ConfigMap {
	data, _ := json.Marshal(map[string]string{"instanceId": id, "atespace": atespace, "actor": "dbx-" + id, "status": status.String()})
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "devbox-instance-" + id, Namespace: namespace, Labels: map[string]string{devboxv1.InstanceRecordLabel: "true"}},
		Data:       map[string]string{devboxv1.InstanceRecordKey: string(data)},
	}
}

func TestDrainBlockers(t *testing.T) {
	const ns, atespace = "plrl-deploy-operator", "devbox-a"
	actor := func(name string, state ateapi.ActorState) *ateapi.Actor {
		return &ateapi.Actor{Metadata: &ateapi.ResourceMetadata{Atespace: atespace, Name: name}, Status: &ateapi.ActorStatus{State: state}}
	}
	running := ateapi.ActorState_ACTOR_STATE_RUNNING
	live := devboxv1.InstanceStatus_INSTANCE_STATUS_RUNNING

	for _, tc := range []struct {
		name    string
		actors  []*ateapi.Actor
		records []client.Object
		listErr bool
		want    []string
	}{
		{
			name:    "a live instance blocks",
			actors:  []*ateapi.Actor{actor("dbx-1", running)},
			records: []client.Object{instanceRecordConfigMap(ns, "1", atespace, live)},
			want:    []string{"dbx-1"},
		},
		{
			name:    "a suspending actor of a live instance blocks",
			actors:  []*ateapi.Actor{actor("dbx-1", ateapi.ActorState_ACTOR_STATE_SUSPENDING)},
			records: []client.Object{instanceRecordConfigMap(ns, "1", atespace, devboxv1.InstanceStatus_INSTANCE_STATUS_SNAPSHOTTING)},
			want:    []string{"dbx-1"},
		},
		{
			name:    "a suspended actor doesn't",
			actors:  []*ateapi.Actor{actor("dbx-1", ateapi.ActorState_ACTOR_STATE_SUSPENDED)},
			records: []client.Object{instanceRecordConfigMap(ns, "1", atespace, devboxv1.InstanceStatus_INSTANCE_STATUS_SUSPENDED)},
		},
		{
			name:   "a warm actor doesn't",
			actors: []*ateapi.Actor{actor("warm-abc", running)},
		},
		{
			name:   "an actor without a record still counts",
			actors: []*ateapi.Actor{actor("dbx-1", running)},
			want:   []string{"dbx-1"},
		},
		{
			name:    "an actor of an ended instance doesn't",
			actors:  []*ateapi.Actor{actor("dbx-1", running)},
			records: []client.Object{instanceRecordConfigMap(ns, "1", atespace, devboxv1.InstanceStatus_INSTANCE_STATUS_COMPLETED)},
		},
		{
			name:    "an ended record of another runner's atespace doesn't free it",
			actors:  []*ateapi.Actor{actor("dbx-1", running)},
			records: []client.Object{instanceRecordConfigMap(ns, "1", "devbox-b", devboxv1.InstanceStatus_INSTANCE_STATUS_COMPLETED)},
			want:    []string{"dbx-1"},
		},
		{
			name:    "an ended record outside the gateway namespace doesn't free it",
			actors:  []*ateapi.Actor{actor("dbx-1", running)},
			records: []client.Object{instanceRecordConfigMap("elsewhere", "1", atespace, devboxv1.InstanceStatus_INSTANCE_STATUS_COMPLETED)},
			want:    []string{"dbx-1"},
		},
		{
			name:   "an ended record without its actor name frees the actor it's named after",
			actors: []*ateapi.Actor{actor("dbx-1", running)},
			records: []client.Object{func() client.Object {
				cm := instanceRecordConfigMap(ns, "1", atespace, live)
				cm.Data[devboxv1.InstanceRecordKey] = `{"instanceId":"1","atespace":"devbox-a","status":"INSTANCE_STATUS_CANCELLED"}`
				return cm
			}()},
		},
		{
			name:   "an unreadable record counts as live",
			actors: []*ateapi.Actor{actor("dbx-1", running)},
			records: []client.Object{&corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: "devbox-instance-1", Namespace: ns, Labels: map[string]string{devboxv1.InstanceRecordLabel: "true"}},
				Data:       map[string]string{devboxv1.InstanceRecordKey: "{"},
			}},
			want: []string{"dbx-1"},
		},
		{
			name:    "every running actor counts when records can't be read",
			actors:  []*ateapi.Actor{actor("dbx-1", running), actor("warm-abc", running)},
			listErr: true,
			want:    []string{"dbx-1"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewWithT(t)
			b := fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme).WithObjects(tc.records...)
			if tc.listErr {
				b = b.WithInterceptorFuncs(interceptor.Funcs{List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
					return errors.New("forbidden")
				}})
			}
			r := &DevboxRunnerReconciler{APIReader: b.Build(), Config: DevboxConfig{OperatorNamespace: ns}}
			got := r.drainBlockers(context.Background(), atespace, tc.actors)
			g.Expect(lo.Map(got, func(a *ateapi.Actor, _ int) string { return a.GetMetadata().GetName() })).To(ConsistOf(lo.ToAnySlice(tc.want)...))
		})
	}
}

func TestIsLastRunnerCountsRunnersBeingDeleted(t *testing.T) {
	g := NewWithT(t)
	scheme := runtime.NewScheme()
	g.Expect(v1alpha1.AddToScheme(scheme)).To(Succeed())
	runner := func(name string, deleting bool) *v1alpha1.DevboxRunner {
		r := &v1alpha1.DevboxRunner{ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID(name)}}
		if deleting {
			r.DeletionTimestamp = lo.ToPtr(metav1.Now())
			r.Finalizers = []string{DevboxRunnerFinalizer}
		}
		return r
	}
	a, b := runner("a", true), runner("b", true)
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(a, b).Build()
	r := &DevboxRunnerReconciler{Client: c, APIReader: c}

	last, err := r.isLastRunner(context.Background(), a)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(last).To(BeFalse(), "b is still draining and needs the gateway")

	// a is done with this controller but another finalizer keeps it around: b is now the last.
	done := runner("a", true)
	done.Finalizers = []string{"example.com/other"}
	c = fake.NewClientBuilder().WithScheme(scheme).WithObjects(done, b).Build()
	r.Client, r.APIReader = c, c
	last, err = r.isLastRunner(context.Background(), b)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(last).To(BeTrue())
}
