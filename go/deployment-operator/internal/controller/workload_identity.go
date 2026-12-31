package controller

import (
	"context"
	"strings"

	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	console "github.com/pluralsh/plural/go/client"
	consoleclient "github.com/pluralsh/plural/go/deployment-operator/pkg/client"

	"github.com/pluralsh/plural/go/deployment-operator/pkg/federation"
)

const (
	workloadTokenVolume = "plural-workload-token"
	// workloadTokenMountPath is where federation.LeafSource reads the workload's service account token from
	workloadTokenMountPath = "/var/run/secrets/plural/token"
	workloadTokenTTL       = int64(60 * 60)
)

// workloadServiceAccounts are the service accounts the console expects each kind of workload to run as, unless the
// workload's job spec names its own, see `Console.Federation.Identity`.
var workloadServiceAccounts = map[string]string{
	federation.KindStackRun:      "plrl-stack-run",
	federation.KindSentinelRun:   "plrl-sentinel-run",
	federation.KindAgentRun:      "plrl-agent-run",
	federation.KindDevboxGateway: devboxGatewayName,
}

// WorkloadIdentities are the identities the operator gives each kind of run by default, which it reports to the console
// on every exchange.  They are only what a console which doesn't take registrations (see registerWorkloadIdentity) holds
// runs to, a run is registered with the identity its pods actually got.  The gateway isn't here, it registers its own.
// Built from the same names the pods are created with, so the two can't drift.
func WorkloadIdentities(operatorNamespace string) map[string]federation.WorkloadIdentity {
	return map[string]federation.WorkloadIdentity{
		federation.KindStackRun:    {Namespace: operatorNamespace, ServiceAccount: workloadServiceAccounts[federation.KindStackRun]},
		federation.KindSentinelRun: {Namespace: operatorNamespace, ServiceAccount: workloadServiceAccounts[federation.KindSentinelRun]},
		// agent runs go in their runtime's namespace, which each runtime reports
		federation.KindAgentRun: {ServiceAccount: workloadServiceAccounts[federation.KindAgentRun]},
	}
}

// applyWorkloadIdentity gives a workload's pod the identity it exchanges for its console token: the service account of
// its kind (unless a job spec chose one) and a projected service account token, minted for that kind's audience and
// mounted only into the containers which talk to the console, so nothing else in the pod can present as the workload.
func applyWorkloadIdentity(spec *corev1.PodSpec, kind string, containers ...string) {
	if spec.ServiceAccountName == "" {
		spec.ServiceAccountName = workloadServiceAccounts[kind]
	}

	spec.Volumes = append(lo.Filter(spec.Volumes, func(v corev1.Volume, _ int) bool { return v.Name != workloadTokenVolume }), corev1.Volume{
		Name: workloadTokenVolume,
		VolumeSource: corev1.VolumeSource{
			Projected: &corev1.ProjectedVolumeSource{
				Sources: []corev1.VolumeProjection{{
					ServiceAccountToken: &corev1.ServiceAccountTokenProjection{
						Audience:          federation.Audience(kind),
						ExpirationSeconds: lo.ToPtr(workloadTokenTTL),
						Path:              "token",
					},
				}},
			},
		},
	})

	mount(spec.Containers, containers)
	mount(spec.InitContainers, containers)
}

func mount(all []corev1.Container, names []string) {
	for i := range all {
		if !lo.Contains(names, all[i].Name) {
			continue
		}

		all[i].VolumeMounts = append(
			lo.Filter(all[i].VolumeMounts, func(m corev1.VolumeMount, _ int) bool { return m.Name != workloadTokenVolume }),
			corev1.VolumeMount{Name: workloadTokenVolume, MountPath: workloadTokenMountPath, ReadOnly: true},
		)
	}
}

// ensureWorkloadServiceAccount creates the default service account of a workload kind in the namespace its pods run in,
// unless the job spec brought its own.
func ensureWorkloadServiceAccount(ctx context.Context, c client.Client, kind, namespace string, spec *corev1.PodSpec) error {
	if spec != nil && spec.ServiceAccountName != "" && spec.ServiceAccountName != workloadServiceAccounts[kind] {
		return nil
	}

	sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{
		Name:      workloadServiceAccounts[kind],
		Namespace: namespace,
		// the workload never calls the kubernetes api as this service account
		Labels: map[string]string{"app.kubernetes.io/managed-by": "deployment-operator"},
	}, AutomountServiceAccountToken: lo.ToPtr(false)}

	if err := c.Create(ctx, sa); err != nil && !apierrors.IsAlreadyExists(err) {
		return err
	}
	return nil
}

// registerWorkloadIdentity tells the console the identity a workload is about to run as: its namespace, the service
// account its pod runs as and the pod's name (or, for a job or deployment, the prefix of its pods' names).  The console
// holds the workload's token to exactly this, so it never has to guess it from conventions shared with the operator.
// It has to happen before the pod exists, as the pod starts exchanging its token right away.
//
// Exactly one of podName and podPrefix is set, and a prefix is the job or deployment's name and the dash which its pods'
// names carry on.
func registerWorkloadIdentity(c consoleclient.Client, kind, id, namespace string, spec *corev1.PodSpec, podName, podPrefix string) error {
	return registerWorkloadIdentityWith(c.RegisterWorkloadIdentity, kind, id, namespace, spec, podName, podPrefix)
}

func registerWorkloadIdentityWith(register func(console.WorkloadIdentityAttributes) error, kind, id, namespace string, spec *corev1.PodSpec, podName, podPrefix string) error {
	sa := workloadServiceAccounts[kind]
	if spec != nil && spec.ServiceAccountName != "" {
		sa = spec.ServiceAccountName
	}

	attrs := console.WorkloadIdentityAttributes{
		Kind:           kind,
		ID:             id,
		Namespace:      namespace,
		ServiceAccount: sa,
	}
	if podName != "" {
		attrs.PodName = lo.ToPtr(podName)
	}
	if podPrefix != "" {
		attrs.PodPrefix = lo.ToPtr(podPrefix)
	}

	err := register(attrs)
	if err != nil && consoleLacksWorkloadIdentities(err) {
		// a console from before this existed verifies workloads against the names it derives itself, which the pods
		// keep carrying, so there is nothing to register with it
		klog.V(1).InfoS("the console does not take workload identities, relying on its defaults", "kind", kind, "id", id)
		return nil
	}
	return err
}

func consoleLacksWorkloadIdentities(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "registerWorkloadIdentity") && strings.Contains(msg, "Cannot query field")
}
