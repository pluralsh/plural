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
	"maps"
	"slices"
	"time"

	"github.com/pluralsh/plural/go/controller/internal/common"
	"github.com/pluralsh/plural/go/controller/internal/identity"
	"github.com/pluralsh/plural/go/controller/internal/plural"
	"github.com/pluralsh/plural/go/polly/algorithms"
	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	console "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/controller/api/v1alpha1"
	consoleclient "github.com/pluralsh/plural/go/controller/internal/client"
	"github.com/pluralsh/plural/go/controller/internal/credentials"
	internaltypes "github.com/pluralsh/plural/go/controller/internal/types"
	"github.com/pluralsh/plural/go/controller/internal/utils"
)

const (
	InfrastructureStackFinalizer    = "deployments.plural.sh/stack-protection"
	requeueAfterInfrastructureStack = 2 * time.Minute
)

// InfrastructureStackReconciler reconciles a InfrastructureStack object
type InfrastructureStackReconciler struct {
	client.Client
	Scheme           *runtime.Scheme
	ConsoleClient    consoleclient.ConsoleClient
	CredentialsCache credentials.NamespaceCredentialsCache
	StackQueue       workqueue.TypedRateLimitingInterface[ctrl.Request]
}

// Queue implements the types.Processor interface.
func (r *InfrastructureStackReconciler) Queue() workqueue.TypedRateLimitingInterface[ctrl.Request] {
	return r.StackQueue
}

func (r *InfrastructureStackReconciler) Name() internaltypes.Reconciler {
	return internaltypes.InfrastructureStackReconciler
}

// +kubebuilder:rbac:groups=deployments.plural.sh,resources=infrastructurestacks,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=deployments.plural.sh,resources=infrastructurestacks/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=deployments.plural.sh,resources=infrastructurestacks/finalizers,verbs=update
// +kubebuilder:rbac:groups="",resources=secrets,verbs=get;list;watch;patch
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch;patch

// Reconcile is part of the main kubernetes reconciliation loop.
func (r *InfrastructureStackReconciler) Reconcile(_ context.Context, req ctrl.Request) (ctrl.Result, error) {
	r.StackQueue.Add(req)
	return ctrl.Result{}, nil
}

// Process implements the types.Processor interface.
func (r *InfrastructureStackReconciler) Process(ctx context.Context, req ctrl.Request) (_ ctrl.Result, reterr error) {
	logger := log.FromContext(ctx)

	stack := &v1alpha1.InfrastructureStack{}
	if err := r.Get(ctx, req.NamespacedName, stack); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	scope, err := common.NewDefaultScope(ctx, r.Client, stack)
	if err != nil {
		logger.Error(err, "failed to create scope")
		return ctrl.Result{}, err
	}
	defer func() {
		if err := scope.PatchObject(); err != nil && reterr == nil {
			reterr = err
		}
	}()

	// Ready mirrors the console stack's status and is only updated by setReadyCondition, so sync errors
	// (reported through Synchronized) and spec updates don't flip a stack that is still healthy.
	if meta.FindStatusCondition(stack.Status.Conditions, v1alpha1.ReadyConditionType.String()) == nil {
		utils.MarkCondition(stack.SetCondition, v1alpha1.ReadyConditionType, v1.ConditionFalse, v1alpha1.ReadyConditionReason, "")
	}

	// Switch to namespace credentials if configured. This has to be done before sending any request to the console.
	scopedClient, nc, err := r.ConsoleClient.ForNamespace(req.Namespace, r.CredentialsCache)
	if err == nil {
		// this reconcile's client, never the one its workers share
		scopedReconciler := *r
		scopedReconciler.ConsoleClient = scopedClient
		r = &scopedReconciler
	}
	credentials.SyncCredentialsInfo(stack, stack.SetCondition, nc, err)
	if err != nil {
		logger.Error(err, "failed to use namespace credentials", "namespaceCredentials", nc, "namespacedName", req.NamespacedName)
		utils.MarkCondition(stack.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, fmt.Sprintf("failed to use %s namespace credentials: %s", nc, err.Error()))
		return ctrl.Result{}, err
	}

	result, err := r.addOrRemoveFinalizer(ctx, stack)
	if result != nil || err != nil {
		return common.HandleRequeue(result, err, stack.SetCondition)
	}

	if err := stack.Spec.Validate(); err != nil {
		utils.MarkCondition(stack.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
		return ctrl.Result{}, err
	}

	attributes, result, err := r.getDynamicAttributes(ctx, stack)
	if result != nil || err != nil {
		return common.HandleRequeue(result, err, stack.SetCondition)
	}

	// Check if resource already exists in the API and only sync the ID
	existing, err := r.stackExists(ctx, stack)
	if err != nil {
		utils.MarkCondition(stack.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
		return ctrl.Result{}, err
	}

	// If the stack already exists and drift detection is disabled, we mark the stack as read-only and update the status
	// with the existing stack ID.
	if existing != nil && !stack.Spec.Reconciliation.DriftDetect() {
		utils.MarkReadOnly(stack)
		return r.handleExistingResource(ctx, stack, existing)
	}

	attr, err := r.getStackAttributes(ctx, stack, attributes)
	if err != nil {
		return common.HandleRequeue(nil, err, stack.SetCondition)
	}

	sha, err := utils.HashObject(attr)
	if err != nil {
		return ctrl.Result{}, err
	}

	if existing == nil {
		st, err := r.ConsoleClient.CreateStack(ctx, *attr)
		if err != nil {
			utils.MarkCondition(stack.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
			return ctrl.Result{}, err
		}

		logger.Info("created stack", "name", stack.StackName())
		stack.Status.ID = st.ID
		stack.Status.SHA = lo.ToPtr(sha)
	}

	changed := false
	if !stack.Status.IsSHAEqual(sha) {
		changed = true
		_, err = r.ConsoleClient.UpdateStack(ctx, stack.Status.GetID(), *attr)
		if err != nil {
			utils.MarkCondition(stack.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
			return ctrl.Result{}, err
		}

		logger.Info("updated stack", "name", stack.StackName())
		stack.Status.SHA = lo.ToPtr(sha)
	}

	result, err = r.setReadyCondition(ctx, stack, existing != nil, changed)
	if result != nil || err != nil {
		return common.HandleRequeue(result, err, stack.SetCondition)
	}
	utils.MarkCondition(stack.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionTrue, v1alpha1.SynchronizedConditionReason, "")

	return ctrl.Result{RequeueAfter: v1alpha1.Jitter(requeueAfterInfrastructureStack)}, nil
}

func (r *InfrastructureStackReconciler) getDynamicAttributes(ctx context.Context, stack *v1alpha1.InfrastructureStack) (*dynamicAttributes, *ctrl.Result, error) {
	clusterID, result, err := r.handleClusterRef(ctx, stack)
	if result != nil || err != nil {
		return nil, result, err
	}

	repositoryID, result, err := r.handleRepositoryRef(ctx, stack)
	if result != nil || err != nil {
		return nil, result, err
	}

	policyEngineRepositoryID, result, err := r.handlePolicyEngineRepositoryRef(ctx, stack)
	if result != nil || err != nil {
		return nil, result, err
	}

	project, result, err := common.Project(ctx, r.Client, r.Scheme, stack)
	if result != nil || err != nil {
		return nil, result, err
	}

	stackDefinitionID, result, err := r.handleStackDefinitionRef(ctx, stack)
	if result != nil || err != nil {
		return nil, result, err
	}

	metrics, result, err := r.handleObservableMetrics(ctx, stack)
	if result != nil || err != nil {
		return nil, result, err
	}

	return &dynamicAttributes{
		clusterID:                clusterID,
		repositoryID:             repositoryID,
		policyEngineRepositoryID: policyEngineRepositoryID,
		projectID:                project.Status.ID,
		definitionID:             stackDefinitionID,
		observableMetrics:        metrics,
	}, nil, nil
}

func (r *InfrastructureStackReconciler) handleExistingResource(ctx context.Context, stack *v1alpha1.InfrastructureStack, apiStack *console.InfrastructureStackIDFragment) (ctrl.Result, error) {
	stack.Status.ID = apiStack.ID

	result, err := r.setReadyCondition(ctx, stack, apiStack != nil, false)
	if result != nil || err != nil {
		return common.HandleRequeue(result, err, stack.SetCondition)
	}

	utils.MarkCondition(stack.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionTrue, v1alpha1.SynchronizedConditionReason, "")
	return ctrl.Result{RequeueAfter: v1alpha1.Jitter(requeueAfterInfrastructureStack)}, nil
}

func (r *InfrastructureStackReconciler) setReadyCondition(ctx context.Context, stack *v1alpha1.InfrastructureStack, exists, changed bool) (*ctrl.Result, error) {
	if !exists {
		utils.MarkCondition(stack.SetCondition, v1alpha1.ReadyConditionType, v1.ConditionFalse, v1alpha1.ReadyConditionReason, "")
		return lo.ToPtr(common.WaitForResources()), nil
	}

	// give the console a moment to process the update; Ready is left as is until the status it produces is read
	if changed {
		return lo.ToPtr(ctrl.Result{RequeueAfter: v1alpha1.Jitter(5 * time.Second)}), nil
	}

	status, err := r.ConsoleClient.GetStackStatus(ctx, *stack.Status.ID)
	if err != nil {
		return nil, err
	}

	switch status.Status {
	case console.StackStatusSuccessful:
		utils.MarkCondition(stack.SetCondition, v1alpha1.ReadyConditionType, v1.ConditionTrue, v1alpha1.ReadyConditionReason, "")
		return nil, nil
	case console.StackStatusFailed, console.StackStatusCancelled, console.StackStatusPendingApproval:
		// unchanged until a new run starts or someone approves, so there's nothing to watch closely
		utils.MarkCondition(stack.SetCondition, v1alpha1.ReadyConditionType, v1.ConditionFalse, v1alpha1.ReadyConditionReason, fmt.Sprintf("stack status is %s", status.Status))
		return nil, nil
	default:
		utils.MarkCondition(stack.SetCondition, v1alpha1.ReadyConditionType, v1.ConditionFalse, v1alpha1.ReadyConditionReason, fmt.Sprintf("stack status is %s", status.Status))
		return lo.ToPtr(common.WaitForResources()), nil
	}
}

// SetupWithManager sets up the controller with the Manager.
func (r *InfrastructureStackReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		WithOptions(controller.Options{MaxConcurrentReconciles: 1}).                                                                 // Requirement for credentials implementation.
		Watches(&v1alpha1.NamespaceCredentials{}, credentials.OnCredentialsChange(r.Client, new(v1alpha1.InfrastructureStackList))). // Reconcile objects on credentials change.
		Watches(&corev1.ConfigMap{}, utils.OwnerRefAnnotationEventHandler(r.Client, new(v1alpha1.InfrastructureStack))).
		Watches(&corev1.Secret{}, utils.OwnerRefAnnotationEventHandler(r.Client, new(v1alpha1.InfrastructureStack))).
		For(&v1alpha1.InfrastructureStack{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Complete(r)
}

func (r *InfrastructureStackReconciler) stackExists(ctx context.Context, stack *v1alpha1.InfrastructureStack) (*console.InfrastructureStackIDFragment, error) {
	stackFragment, err := r.ConsoleClient.GetStackByName(ctx, stack.StackName())
	if err != nil {
		if errors.IsNotFound(err) {
			return nil, nil
		}
		return nil, err
	}

	if stackFragment != nil && stackFragment.ID != nil && stack.Status.GetID() != *stackFragment.ID {
		stack.Status.ID = stackFragment.ID
	}

	return stackFragment, nil
}

func (r *InfrastructureStackReconciler) addOrRemoveFinalizer(ctx context.Context, stack *v1alpha1.InfrastructureStack) (*ctrl.Result, error) {
	logger := log.FromContext(ctx)

	if stack.DeletionTimestamp.IsZero() && !controllerutil.ContainsFinalizer(stack, InfrastructureStackFinalizer) {
		controllerutil.AddFinalizer(stack, InfrastructureStackFinalizer)
	}

	if !stack.DeletionTimestamp.IsZero() {
		stackFragment, err := r.ConsoleClient.GetFullStackByName(ctx, stack.StackName())
		if err != nil && !errors.IsNotFound(err) {
			utils.MarkCondition(stack.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
			return nil, err
		}
		if stackFragment != nil && !stack.Status.IsReadonly() {
			if stackFragment.DeletedAt != nil {
				logger.Info("waiting for the stack")
				return lo.ToPtr(common.Wait()), nil
			}
			if stack.Spec.Detach {
				if err := r.ConsoleClient.DetachStack(ctx, stack.Status.GetID()); err != nil {
					utils.MarkCondition(stack.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
					return nil, err
				}
			} else {
				if err := r.ConsoleClient.DeleteStack(ctx, stack.Status.GetID()); err != nil {
					utils.MarkCondition(stack.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
					return nil, err
				}
			}
			return lo.ToPtr(common.WaitForResources()), nil
		}
		controllerutil.RemoveFinalizer(stack, InfrastructureStackFinalizer)
		logger.Info("stack deleted successfully")
		return lo.ToPtr(common.WaitForResources()), nil
	}
	return nil, nil
}

type dynamicAttributes struct {
	clusterID                string
	repositoryID             string
	policyEngineRepositoryID *string
	projectID                *string
	definitionID             *string
	observableMetrics        []console.ObservableMetricAttributes
}

func (r *InfrastructureStackReconciler) getStackAttributes(
	ctx context.Context,
	stack *v1alpha1.InfrastructureStack,
	attributes *dynamicAttributes,
) (*console.StackAttributes, error) {
	attr := &console.StackAttributes{
		Name:              stack.StackName(),
		Type:              stack.Spec.Type,
		RepositoryID:      attributes.repositoryID,
		ClusterID:         attributes.clusterID,
		ProjectID:         attributes.projectID,
		DefinitionID:      attributes.definitionID,
		ObservableMetrics: lo.ToSlicePtr(attributes.observableMetrics),
		ManageState:       stack.Spec.ManageState,
		AgentID:           stack.Spec.AgentId,
		Interval:          stack.Spec.Interval,
		Workdir:           stack.Spec.Workdir,
		Git: console.GitRefAttributes{
			Ref:    stack.Spec.Git.Ref,
			Folder: stack.Spec.Git.Folder,
		},
		Configuration: r.stackConfigurationAttributes(stack.Spec.Configuration),
		Approval:      stack.Spec.Approval,
		Files:         make([]*console.StackFileAttributes, 0),
		PolicyEngine:  stack.Spec.PolicyEngine.Attributes(attributes.policyEngineRepositoryID),
	}

	if stack.Spec.ScmConnectionRef != nil {
		connection := &v1alpha1.ScmConnection{}
		if err := r.Get(ctx, types.NamespacedName{Name: stack.Spec.ScmConnectionRef.Name, Namespace: stack.Spec.ScmConnectionRef.Namespace}, connection); err != nil {
			return nil, err
		}
		attr.ConnectionID = connection.Status.ID
	}

	if stack.Spec.Actor != nil {
		userID, err := identity.Cache().GetUserID(*stack.Spec.Actor)
		if err != nil {
			return nil, err
		}
		attr.ActorID = &userID
	}

	if stack.Spec.Cron != nil {
		attr.Cron = &console.StackCronAttributes{
			Crontab:     stack.Spec.Cron.Crontab,
			AutoApprove: stack.Spec.Cron.AutoApprove,
			Overrides:   r.stackOverridesAttributes(stack.Spec.Cron.Overrides),
			TrackRef:    stack.Spec.Cron.TrackRef,
		}
	}

	for _, file := range stack.Spec.Files {
		secret := &corev1.Secret{}
		name := types.NamespacedName{Name: file.SecretRef.Name, Namespace: stack.GetNamespace()}
		if err := r.Get(ctx, name, secret); err != nil {
			return nil, err
		}
		// sorted so the attributes hash, and the stack's files, don't depend on map order
		for _, k := range slices.Sorted(maps.Keys(secret.Data)) {
			attr.Files = append(attr.Files, &console.StackFileAttributes{
				Path:    fmt.Sprintf("%s/%s", file.MountPath, k),
				Content: string(secret.Data[k]),
			})
		}
	}

	for _, env := range stack.Spec.Environment {
		var isSecret *bool
		var value string

		switch {
		case env.Value != nil:
			value = *env.Value
		case env.SecretKeyRef != nil:
			secret := &corev1.Secret{}
			name := types.NamespacedName{Name: env.SecretKeyRef.Name, Namespace: stack.GetNamespace()}
			if err := r.Get(ctx, name, secret); err != nil {
				return nil, err
			}

			if err := utils.AddOwnerRefAnnotation(ctx, r.Client, stack, secret); err != nil {
				return nil, err
			}

			isSecret = lo.ToPtr(true)
			rawData, ok := secret.Data[env.SecretKeyRef.Key]
			if !ok {
				return nil, fmt.Errorf("can not find secret data for the key %s", env.SecretKeyRef.Key)
			}
			value = string(rawData)
		case env.ConfigMapRef != nil:
			configMap := &corev1.ConfigMap{}
			name := types.NamespacedName{Name: env.ConfigMapRef.Name, Namespace: stack.GetNamespace()}
			if err := r.Get(ctx, name, configMap); err != nil {
				return nil, err
			}

			if err := utils.AddOwnerRefAnnotation(ctx, r.Client, stack, configMap); err != nil {
				return nil, err
			}

			rawData, ok := configMap.Data[env.ConfigMapRef.Key]
			if !ok {
				return nil, fmt.Errorf("can not find config map data for the key %s", env.ConfigMapRef.Key)
			}
			value = rawData
		}

		attr.Environment = append(attr.Environment, &console.StackEnvironmentAttributes{
			Name:   env.Name,
			Value:  value,
			Secret: isSecret,
		})
	}

	jobSpec, err := common.GateJobAttributes(stack.Spec.JobSpec)
	if err != nil {
		return nil, err
	}
	attr.JobSpec = jobSpec

	if stack.Spec.Bindings != nil {
		attr.ReadBindings, err = common.BindingsAttributes(stack.Spec.Bindings.Read)
		if err != nil {
			return nil, err
		}

		attr.WriteBindings, err = common.BindingsAttributes(stack.Spec.Bindings.Write)
		if err != nil {
			return nil, err
		}
	}

	if id, ok := stack.GetAnnotations()[InventoryAnnotation]; ok && id != "" {
		attr.ParentID = lo.ToPtr(id)
	}

	if stack.Spec.Tags != nil {
		tags := make([]*console.TagAttributes, 0, len(stack.Spec.Tags))
		for _, name := range slices.Sorted(maps.Keys(stack.Spec.Tags)) {
			tags = append(tags, &console.TagAttributes{Name: name, Value: stack.Spec.Tags[name]})
		}
		attr.Tags = tags
	}

	if stack.Spec.Variables != nil {
		attr.Variables = lo.ToPtr(string(stack.Spec.Variables.Raw))
	}

	return attr, nil
}

func (r *InfrastructureStackReconciler) stackOverridesAttributes(overrides *v1alpha1.StackOverrides) *console.StackOverridesAttributes {
	if overrides == nil {
		return nil
	}

	result := &console.StackOverridesAttributes{}

	if overrides.Terraform != nil {
		result.Terraform = &console.TerraformConfigurationAttributes{
			Parallelism:  overrides.Terraform.Parallelism,
			Refresh:      overrides.Terraform.Refresh,
			ApproveEmpty: overrides.Terraform.ApproveEmpty,
			Tofu:         overrides.Terraform.Tofu,
			TofuRegistry: overrides.Terraform.TofuRegistry,
		}
	}

	if overrides.Terragrunt != nil {
		result.Terragrunt = &console.TerragruntConfigurationAttributes{
			Parallelism:  overrides.Terragrunt.Parallelism,
			Refresh:      overrides.Terragrunt.Refresh,
			ApproveEmpty: overrides.Terragrunt.ApproveEmpty,
			RunAll:       overrides.Terragrunt.RunAll,
		}
	}

	if overrides.Pulumi != nil {
		result.Pulumi = &console.PulumiConfigurationAttributes{
			Parallel:     overrides.Pulumi.Parallel,
			Refresh:      overrides.Pulumi.Refresh,
			ApproveEmpty: overrides.Pulumi.ApproveEmpty,
			Stack:        overrides.Pulumi.Stack,
			BackendURL:   overrides.Pulumi.BackendUrl,
		}
	}

	return result
}

func (r *InfrastructureStackReconciler) stackConfigurationAttributes(conf *v1alpha1.StackConfiguration) *console.StackConfigurationAttributes {
	if conf == nil {
		return &console.StackConfigurationAttributes{}
	}

	attrs := &console.StackConfigurationAttributes{
		Version:    conf.Version,
		Image:      conf.Image,
		Tag:        conf.Tag,
		AiApproval: conf.AiApproval.Attributes(),
	}

	if conf.Terraform != nil {
		attrs.Terraform = &console.TerraformConfigurationAttributes{
			Parallelism:  conf.Terraform.Parallelism,
			Refresh:      conf.Terraform.Refresh,
			ApproveEmpty: conf.Terraform.ApproveEmpty,
			Tofu:         conf.Terraform.Tofu,
			TofuRegistry: conf.Terraform.TofuRegistry,
		}
	}

	if conf.Terragrunt != nil {
		attrs.Terragrunt = &console.TerragruntConfigurationAttributes{
			Parallelism:  conf.Terragrunt.Parallelism,
			Refresh:      conf.Terragrunt.Refresh,
			ApproveEmpty: conf.Terragrunt.ApproveEmpty,
			RunAll:       conf.Terragrunt.RunAll,
		}
	}

	if conf.Pulumi != nil {
		attrs.Pulumi = &console.PulumiConfigurationAttributes{
			Parallel:     conf.Pulumi.Parallel,
			Refresh:      conf.Pulumi.Refresh,
			ApproveEmpty: conf.Pulumi.ApproveEmpty,
			Stack:        conf.Pulumi.Stack,
			BackendURL:   conf.Pulumi.BackendUrl,
		}
	}

	if conf.Ansible != nil {
		attrs.Ansible = &console.AnsibleConfigurationAttributes{
			Playbook:       conf.Ansible.Playbook,
			Inventory:      conf.Ansible.Inventory,
			AdditionalArgs: conf.Ansible.AdditionalArgs,
			PrivateKeyFile: conf.Ansible.PrivateKeyFile,
			ConfigFile:     conf.Ansible.ConfigFile,
			SupportsCheck:  conf.Ansible.SupportsCheck,
			DeletePlaybook: conf.Ansible.DeletePlaybook,
		}
	}

	if conf.Hooks != nil {
		attrs.Hooks = algorithms.Map(conf.Hooks, func(h *v1alpha1.StackHook) *console.StackHookAttributes {
			return &console.StackHookAttributes{Cmd: h.Cmd, Args: lo.ToSlicePtr(h.Args), AfterStage: h.AfterStage}
		})
	}

	return attrs
}

// handleClusterRef ensures that stack has a cluster reference configured and waits for it to be
// ready before allowing main reconcile loop to continue. In case cluster reference is misconfigured,
// it will return with error and block the reconcile process from continuing.
func (r *InfrastructureStackReconciler) handleClusterRef(ctx context.Context, stack *v1alpha1.InfrastructureStack) (string, *ctrl.Result, error) {
	if stack.Spec.Cluster != nil {
		id, err := plural.Cache().GetClusterID(lo.FromPtr(stack.Spec.Cluster))
		if err != nil {
			return "", nil, err
		}
		return lo.FromPtr(id), nil, nil
	}

	cluster := &v1alpha1.Cluster{}
	if err := r.Get(ctx, client.ObjectKey{Name: stack.Spec.ClusterRef.Name, Namespace: stack.Spec.ClusterRef.Namespace}, cluster); err != nil {
		return "", nil, err
	}

	if !cluster.Status.HasID() {
		return "", lo.ToPtr(common.Wait()), fmt.Errorf("cluster is not ready")
	}

	return *cluster.Status.ID, nil, nil
}

// handleRepositoryRef ensures that stack has a repository reference configured and waits for it to be
// ready before allowing main reconcile loop to continue. In case project ref is misconfigured, it will
// return with error and block the reconcile process from continuing.
func (r *InfrastructureStackReconciler) handleRepositoryRef(ctx context.Context, stack *v1alpha1.InfrastructureStack) (string, *ctrl.Result, error) {
	if stack.Spec.Git.HasUrl() {
		id, err := plural.Cache().GetGitRepoID(lo.FromPtr(stack.Spec.Git.Url))
		if err != nil {
			return "", nil, err
		}
		return lo.FromPtr(id), nil, nil
	}

	repository := &v1alpha1.GitRepository{}
	if err := r.Get(ctx, client.ObjectKey{Name: stack.Spec.RepositoryRef.Name, Namespace: stack.Spec.RepositoryRef.Namespace}, repository); err != nil {
		return "", nil, err
	}

	if !repository.Status.HasID() {
		return "", lo.ToPtr(common.Wait()), fmt.Errorf("repository is not ready")
	}

	if repository.Status.Health == v1alpha1.GitHealthFailed {
		return "", lo.ToPtr(common.Wait()), fmt.Errorf("repository is not healthy")
	}

	return *repository.Status.ID, nil, nil
}

// handlePolicyEngineRepositoryRef resolves an optional Git repository for policy configuration.
// If policyEngine.git.url is set, the ID is resolved via the Plural cache (same as stack git).
// Otherwise, if policyEngine.repositoryRef is set, the GitRepository CR is waited on.
func (r *InfrastructureStackReconciler) handlePolicyEngineRepositoryRef(ctx context.Context, stack *v1alpha1.InfrastructureStack) (*string, *ctrl.Result, error) {
	pe := stack.Spec.PolicyEngine
	if pe == nil {
		return nil, nil, nil
	}

	if pe.Git != nil && pe.Git.HasUrl() {
		id, err := plural.Cache().GetGitRepoID(lo.FromPtr(pe.Git.Url))
		if err != nil {
			return nil, nil, err
		}
		return id, nil, nil
	}

	if pe.RepositoryRef == nil || pe.RepositoryRef.Name == "" {
		return nil, nil, nil
	}

	repository := &v1alpha1.GitRepository{}
	if err := r.Get(ctx, client.ObjectKey{Name: pe.RepositoryRef.Name, Namespace: pe.RepositoryRef.Namespace}, repository); err != nil {
		return nil, nil, err
	}

	if !repository.Status.HasID() {
		return nil, lo.ToPtr(common.Wait()), fmt.Errorf("policy engine git repository is not ready")
	}

	if repository.Status.Health == v1alpha1.GitHealthFailed {
		return nil, lo.ToPtr(common.Wait()), fmt.Errorf("policy engine git repository is not healthy")
	}

	return repository.Status.ID, nil, nil
}

// handleStackDefinitionRef checks if stack has a stack definition reference configured and waits for it
// to be ready before allowing main reconcile loop to continue. In case stack definition reference is not
// configured, it will return early and allow the reconcile process to continue.
func (r *InfrastructureStackReconciler) handleStackDefinitionRef(ctx context.Context, stack *v1alpha1.InfrastructureStack) (*string, *ctrl.Result, error) {
	if !stack.HasStackDefinitionRef() {
		return nil, nil, nil
	}

	if stack.Spec.Type != console.StackTypeCustom {
		return nil, nil, fmt.Errorf("stack definition reference can only be used when stack type is set to custom, type: %s", stack.Spec.Type)
	}

	stackDefinition := &v1alpha1.StackDefinition{}
	if err := r.Get(ctx, stack.StackDefinitionObjectKey(), stackDefinition); err != nil {
		return nil, nil, err
	}

	if !stackDefinition.Status.HasID() {
		return nil, lo.ToPtr(common.Wait()), fmt.Errorf("stack definition is not ready")
	}

	return stackDefinition.Status.ID, nil, nil
}

// handleObservableMetrics checks if stack has observable metrics configured and waits for observability providers
// to be ready before allowing main reconcile loop to continue. In case observable metrics are not
// configured, it will return early and allow the reconcile process to continue.
func (r *InfrastructureStackReconciler) handleObservableMetrics(
	ctx context.Context,
	stack *v1alpha1.InfrastructureStack,
) ([]console.ObservableMetricAttributes, *ctrl.Result, error) {
	logger := log.FromContext(ctx)
	metrics := make([]console.ObservableMetricAttributes, 0)

	if !stack.HasObservableMetrics() {
		return nil, nil, nil
	}

	for _, om := range stack.Spec.ObservableMetrics {
		obsProvider := &v1alpha1.ObservabilityProvider{}
		key := client.ObjectKey{
			Namespace: om.ObservabilityProviderRef.Namespace,
			Name:      om.ObservabilityProviderRef.Name,
		}

		if err := r.Get(ctx, key, obsProvider); err != nil {
			utils.MarkCondition(stack.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReasonError, err.Error())
			return nil, nil, err
		}

		if !obsProvider.Status.HasID() {
			logger.Info("ObservabilityProvider not ready", "provider", key)
			utils.MarkCondition(stack.SetCondition, v1alpha1.SynchronizedConditionType, v1.ConditionFalse, v1alpha1.SynchronizedConditionReason, "stack definition is not ready")
			return nil, lo.ToPtr(common.WaitForResources()), nil
		}

		metrics = append(metrics, console.ObservableMetricAttributes{
			Identifier: om.Identifier,
			ProviderID: *obsProvider.Status.ID,
		})
	}

	return metrics, nil, nil
}
