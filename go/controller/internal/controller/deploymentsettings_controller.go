/*
Copyright 2023.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"fmt"

	"github.com/pluralsh/plural/go/controller/internal/common"
	"github.com/samber/lo"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/yaml"

	console "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/controller/api/v1alpha1"
	consoleclient "github.com/pluralsh/plural/go/controller/internal/client"
	"github.com/pluralsh/plural/go/controller/internal/credentials"
	"github.com/pluralsh/plural/go/controller/internal/utils"
)

const (
	deploymentSettingsName      = "global"
	deploymentSettingsNamespace = "plrl-deploy-operator"
)

// DeploymentSettingsReconciler reconciles a DeploymentSettings object
type DeploymentSettingsReconciler struct {
	client.Client
	Scheme           *runtime.Scheme
	ConsoleClient    consoleclient.ConsoleClient
	CredentialsCache credentials.NamespaceCredentialsCache
}

//+kubebuilder:rbac:groups=deployments.plural.sh,resources=deploymentsettings,verbs=get;list;watch;create;update;patch;delete
//+kubebuilder:rbac:groups=deployments.plural.sh,resources=deploymentsettings/status,verbs=get;update;patch
//+kubebuilder:rbac:groups=deployments.plural.sh,resources=deploymentsettings/finalizers,verbs=update

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
func (r *DeploymentSettingsReconciler) Reconcile(ctx context.Context, req ctrl.Request) (_ ctrl.Result, reterr error) {
	logger := log.FromContext(ctx)

	settings := &v1alpha1.DeploymentSettings{}
	if err := r.Get(ctx, req.NamespacedName, settings); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	scope, err := common.NewDefaultScope(ctx, r.Client, settings)
	if err != nil {
		logger.Error(err, "failed to create scope")
		return ctrl.Result{}, err
	}
	defer func() {
		if err := scope.PatchObject(); err != nil && reterr == nil {
			reterr = err
		}
	}()

	utils.MarkCondition(settings.SetCondition, v1alpha1.ReadyConditionType, v1.ConditionFalse, v1alpha1.ReadyConditionReason, "")

	// make sure there is only one CRD object with the `global` name and the agent namespace
	if settings.Name != deploymentSettingsName || settings.Namespace != deploymentSettingsNamespace {
		utils.MarkCondition(settings.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, fmt.Sprintf("ignoring because of invalid name/namespace, only the %s/%s DeploymentSettings will be reconciled", deploymentSettingsName, deploymentSettingsNamespace))
		return ctrl.Result{}, nil
	}

	// Switch to namespace credentials if configured. This has to be done before sending any request to the console.
	scopedClient, nc, err := r.ConsoleClient.ForNamespace(req.Namespace, r.CredentialsCache)
	if err == nil {
		// this reconcile's client, never the one its workers share
		scopedReconciler := *r
		scopedReconciler.ConsoleClient = scopedClient
		r = &scopedReconciler
	}
	credentials.SyncCredentialsInfo(settings, settings.SetCondition, nc, err)
	if err != nil {
		logger.Error(err, "failed to use namespace credentials", "namespaceCredentials", nc, "namespacedName", req.NamespacedName)
		utils.MarkCondition(settings.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, fmt.Sprintf("failed to use %s namespace credentials: %s", nc, err.Error()))
		return ctrl.Result{}, err
	}

	if !settings.GetDeletionTimestamp().IsZero() {
		return ctrl.Result{}, nil
	}

	ds, err := r.ConsoleClient.GetDeploymentSettings(ctx)
	if err != nil {
		utils.MarkCondition(settings.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
		return ctrl.Result{}, err
	}

	sha, err := r.syncSHA(ctx, settings)
	if err != nil {
		return common.HandleRequeue(nil, err, settings.SetCondition)
	}
	if !settings.Status.IsSHAEqual(sha) {
		logger.Info("upsert deployment settings", "name", settings.Name)
		attr, err := r.genDeploymentSettingsAttr(ctx, settings)
		if err != nil {
			return common.HandleRequeue(nil, err, settings.SetCondition)
		}

		_, err = r.ConsoleClient.UpdateDeploymentSettings(ctx, *attr)
		if err != nil {
			utils.MarkCondition(settings.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
			return ctrl.Result{}, err
		}
		settings.Status.SHA = lo.ToPtr(sha)
	}
	settings.Status.ID = lo.ToPtr(ds.ID)
	utils.MarkCondition(settings.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionTrue, v1alpha1.SynchronizedConditionReason, "")
	utils.MarkCondition(settings.SetCondition, v1alpha1.ReadyConditionType, v1.ConditionTrue, v1alpha1.ReadyConditionReason, "")
	return settings.Spec.Reconciliation.Requeue(), nil
}

// syncSHA is what decides whether the settings need syncing to Console: the spec's hash, plus the contents of the
// secrets the siem sinks reference so a rotated token is picked up on the next reconcile.  Specs without a siem block
// keep exactly the hash of their spec.
func (r *DeploymentSettingsReconciler) syncSHA(ctx context.Context, settings *v1alpha1.DeploymentSettings) (string, error) {
	sha, err := utils.HashObject(settings.Spec)
	if err != nil {
		return "", err
	}

	tokens, err := settings.Spec.Siem.Tokens(ctx, r.Client, settings.Namespace)
	if err != nil || len(tokens) == 0 {
		return sha, err
	}

	return utils.HashObject(map[string]any{"spec": sha, "siemTokens": tokens})
}

// SetupWithManager sets up the controller with the Manager.
func (r *DeploymentSettingsReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		WithOptions(controller.Options{MaxConcurrentReconciles: 1}).                                                                // Requirement for credentials implementation.
		Watches(&v1alpha1.NamespaceCredentials{}, credentials.OnCredentialsChange(r.Client, new(v1alpha1.DeploymentSettingsList))). // Reconcile objects on credentials change.
		For(&v1alpha1.DeploymentSettings{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Complete(r)
}

func (r *DeploymentSettingsReconciler) genDeploymentSettingsAttr(ctx context.Context, settings *v1alpha1.DeploymentSettings) (*console.DeploymentSettingsAttributes, error) {
	attr := &console.DeploymentSettingsAttributes{
		MgmtRepo: settings.Spec.ManagementRepo,
		Cost:     settings.Spec.Cost.Attributes(),
		Metrics:  settings.Spec.Metrics.Attributes(),
		Security: settings.Spec.Security.Attributes(),
	}

	helmValues, templateable, err := agentHelmValuesAttributes(settings.Spec)
	if err != nil {
		return nil, err
	}
	attr.AgentHelmValues = helmValues
	attr.AgentHelmValuesTemplateable = templateable
	if settings.Spec.PrometheusConnection != nil {
		pc, err := settings.Spec.PrometheusConnection.Attributes(ctx, r.Client, settings.Namespace)
		if err != nil {
			return nil, err
		}
		attr.PrometheusConnection = pc
	}
	if settings.Spec.LokiConnection != nil {
		lc, err := settings.Spec.LokiConnection.Attributes(ctx, r.Client, settings.Namespace)
		if err != nil {
			return nil, err
		}
		attr.LokiConnection = lc
	}
	if settings.Spec.AI != nil {
		ai, err := settings.Spec.AI.Attributes(ctx, r.Client, settings.Namespace)
		if err != nil {
			return nil, err
		}
		attr.Ai = ai
	}
	if settings.Spec.Logging != nil {
		logging, err := settings.Spec.Logging.Attributes(ctx, r.Client, settings.Namespace)
		if err != nil {
			return nil, err
		}
		attr.Logging = logging
	}
	if settings.Spec.Siem != nil {
		siem, err := settings.Spec.Siem.Attributes(ctx, r.Client, settings.Namespace)
		if err != nil {
			return nil, err
		}
		attr.Siem = siem
	}
	if settings.Spec.Stacks != nil {
		var jobSpec *console.GateJobAttributes
		var err error
		var connectionID *string
		if settings.Spec.Stacks.JobSpec != nil {
			jobSpec, err = common.GateJobAttributes(settings.Spec.Stacks.JobSpec)
			if err != nil {
				return nil, err
			}
		}
		if settings.Spec.Stacks.ConnectionRef != nil {
			connection := &v1alpha1.ScmConnection{}
			if err := r.Get(ctx, types.NamespacedName{Name: settings.Spec.Stacks.ConnectionRef.Name, Namespace: settings.Spec.Stacks.ConnectionRef.Namespace}, connection); err != nil {
				return nil, err
			}
			connectionID = connection.Status.ID
		}
		attr.Stacks = &console.StackSettingsAttributes{
			JobSpec:      jobSpec,
			ConnectionID: connectionID,
		}
	}
	if settings.Spec.Bindings != nil {
		var err error

		attr.ReadBindings, err = common.BindingsAttributes(settings.Spec.Bindings.Read)
		if err != nil {
			return nil, err
		}

		attr.WriteBindings, err = common.BindingsAttributes(settings.Spec.Bindings.Write)
		if err != nil {
			return nil, err
		}

		attr.CreateBindings, err = common.BindingsAttributes(settings.Spec.Bindings.Create)
		if err != nil {
			return nil, err
		}

		attr.GitBindings, err = common.BindingsAttributes(settings.Spec.Bindings.Git)
		if err != nil {
			return nil, err
		}
	}

	if settings.Spec.DeploymentRepositoryRef != nil {
		id, err := getGitRepoID(ctx, r.Client, *settings.Spec.DeploymentRepositoryRef)
		if err != nil {
			return nil, err
		}
		attr.DeployerRepositoryID = id
	}

	if settings.Spec.ScaffoldsRepositoryRef != nil {
		id, err := getGitRepoID(ctx, r.Client, *settings.Spec.ScaffoldsRepositoryRef)
		if err != nil {
			return nil, err
		}
		attr.ArtifactRepositoryID = id
	}

	return attr, nil
}

// agentHelmValuesAttributes resolves the agent helm values sent to the Console API.
// A non-empty AgentHelmValuesTemplate is sent verbatim as a template and replaces AgentHelmValues.
func agentHelmValuesAttributes(spec v1alpha1.DeploymentSettingsSpec) (values *string, templateable *bool, err error) {
	if template := lo.FromPtr(spec.AgentHelmValuesTemplate); template != "" {
		return lo.ToPtr(template), lo.ToPtr(true), nil
	}

	if spec.AgentHelmValues != nil {
		var obj runtime.Object
		if err := runtime.Convert_runtime_RawExtension_To_runtime_Object(spec.AgentHelmValues, &obj, nil); err != nil {
			return nil, nil, err
		}
		rawHelmValues, err := yaml.Marshal(obj)
		if err != nil {
			return nil, nil, err
		}
		values = lo.ToPtr(string(rawHelmValues))
	}
	return values, spec.AgentHelmValuesTemplateable, nil
}

func getGitRepoID(ctx context.Context, c client.Client, namespacedName v1alpha1.NamespacedName) (*string, error) {
	gitRepo := &v1alpha1.GitRepository{}
	if err := c.Get(ctx, types.NamespacedName{Name: namespacedName.Name, Namespace: namespacedName.Namespace}, gitRepo); err != nil {
		return nil, err
	}
	return gitRepo.Status.ID, nil
}
