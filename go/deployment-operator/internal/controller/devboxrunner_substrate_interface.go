package controller

import (
	"context"
	"fmt"

	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/pluralsh/plural/go/deployment-operator/api/v1alpha1"
	"github.com/pluralsh/plural/go/deployment-operator/internal/utils"
)

const (
	// substrateInterfaceConfigMap is the ConfigMap the agent-substrate chart writes to the Substrate namespace.
	substrateInterfaceConfigMap = "substrate-interface"
	// substrateInterface is the Substrate API flavor devbox templates are built against: Plural's fork, whose
	// containers take securityContext.privileged and whose WorkerPools take sandboxClasses[].allowPrivilegedActors.
	// Bump it with the chart's substrate-interface.yaml whenever devboxes depend on a changed Substrate API.
	substrateInterface = "pluralsh.privileged-actors.v1"
)

// substrateFeatures is what the installed Substrate offers devboxes, as its substrate-interface ConfigMap reports.
type substrateFeatures struct {
	// Privileged is false when Substrate runs with --disable-privileged-actors, so boxes get capabilities instead.
	Privileged bool
}

// checkSubstrateInterface sets the SubstrateInterface condition from the substrate-interface ConfigMap. It returns
// ok only when the ConfigMap names substrateInterface; otherwise the runner must not build templates.
func (r *DevboxRunnerReconciler) checkSubstrateInterface(ctx context.Context, runner *v1alpha1.DevboxRunner) (substrateFeatures, bool, error) {
	ns := r.Config.SubstrateNamespace
	cm := &corev1.ConfigMap{}
	if err := r.APIReader.Get(ctx, client.ObjectKey{Name: substrateInterfaceConfigMap, Namespace: ns}, cm); err != nil {
		if !apierrors.IsNotFound(err) {
			utils.MarkCondition(runner.SetCondition, v1alpha1.DevboxSubstrateInterfaceConditionType, metav1.ConditionUnknown, v1alpha1.ErrorConditionReason, err.Error())
			return substrateFeatures{}, false, err
		}
		utils.MarkCondition(runner.SetCondition, v1alpha1.DevboxSubstrateInterfaceConditionType, metav1.ConditionFalse, v1alpha1.DevboxMisconfiguredReason,
			fmt.Sprintf("no ConfigMap %s/%s: install Substrate with the agent-substrate chart, which registers the Substrate interface (this operator needs %s)",
				ns, substrateInterfaceConfigMap, substrateInterface))
		return substrateFeatures{}, false, nil
	}

	got, version := cm.Data["interface"], cm.Data["version"]
	if got != substrateInterface {
		utils.MarkCondition(runner.SetCondition, v1alpha1.DevboxSubstrateInterfaceConditionType, metav1.ConditionFalse, v1alpha1.DevboxMisconfiguredReason,
			fmt.Sprintf("Substrate %s serves interface %q, but this operator needs %q; install the agent-substrate chart that matches this deployment-operator",
				version, got, substrateInterface))
		return substrateFeatures{}, false, nil
	}

	features := substrateFeatures{Privileged: cm.Data["privilegedActors"] == stringTrue}
	utils.MarkCondition(runner.SetCondition, v1alpha1.DevboxSubstrateInterfaceConditionType, metav1.ConditionTrue, v1alpha1.ReadyConditionReason,
		fmt.Sprintf("Substrate %s serves %s, privileged actors %s", version, got, lo.Ternary(features.Privileged, "allowed", "disabled")))
	return features, true, nil
}
