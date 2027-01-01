package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func init() {
	SchemeBuilder.Register(&TemporaryCredential{}, &TemporaryCredentialList{})
}

// +kubebuilder:object:root=true

// TemporaryCredentialList contains a list of TemporaryCredential resources.
type TemporaryCredentialList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []TemporaryCredential `json:"items"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Namespaced
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="ID",type="string",JSONPath=".status.id",description="ID of the TemporaryCredential in the Console API."
// +kubebuilder:printcolumn:name="GROUP",type="string",JSONPath=".spec.groupName",description="Group an activated request elevates the requester with"
// +kubebuilder:printcolumn:name="DURATION",type="string",JSONPath=".spec.duration",description="How long an activated request lasts"

// TemporaryCredential defines just-in-time access that users can request for a limited time,
// subject to approval.
//
// Every TemporaryCredential is tied to a group named plrl:jit:{name} (see spec.groupName). The group can
// never have members, so anything bound to it stays inert until a user's request for this credential is
// approved by enough approvers and the requester activates it. An activated request elevates the
// requester's Console permissions with the group (so it can be bound in Console policy bindings) for
// spec.duration.
//
// A request can also name a cluster the credential applies to (see spec.projectRef, spec.tags and
// spec.clusterRefs) to get a jwt carrying the group for that cluster only, for Kubernetes RBAC there.
// Operators grant the group Kubernetes permissions with ordinary RoleBindings or ClusterRoleBindings
// on those clusters, e.g.:
//
//	subjects:
//	- kind: Group
//	  name: plrl:jit:prod-admin
//	  apiGroup: rbac.authorization.k8s.io
type TemporaryCredential struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Spec reflects a Console API temporary credential spec.
	// +kubebuilder:validation:Required
	Spec TemporaryCredentialSpec `json:"spec"`

	// Status represents the current state of this resource.
	// +kubebuilder:validation:Optional
	Status Status `json:"status,omitempty"`
}

// ConsoleID implements [PluralResource] interface.
func (in *TemporaryCredential) ConsoleID() *string {
	return in.Status.ID
}

// ConsoleName implements [PluralResource] interface.
func (in *TemporaryCredential) ConsoleName() string {
	if in.Spec.Name != nil && len(*in.Spec.Name) > 0 {
		return *in.Spec.Name
	}

	return in.Name
}

func (in *TemporaryCredential) SetCondition(condition metav1.Condition) {
	meta.SetStatusCondition(&in.Status.Conditions, condition)
}

func (in *TemporaryCredential) Diff(hasher Hasher) (changed bool, sha string, err error) {
	currentSha, err := hasher(in.Spec)
	if err != nil {
		return false, "", err
	}

	return !in.Status.IsSHAEqual(currentSha), currentSha, nil
}

// TemporaryCredentialSpec defines the desired state of a TemporaryCredential.
// Note that any change to the credential in the Console API cancels all of its open requests,
// so approvals always apply to the current definition.
//
// The clusters a request can name to also get a jwt are selected by projectRef, tags and clusterRefs.
// Each one that is set narrows the selection further, and a cluster must match all of them, e.g. projectRef
// together with tags selects only the clusters of that project carrying those tags. With none of them set
// the credential applies to no cluster and only elevates Console permissions.
type TemporaryCredentialSpec struct {
	// Name of the credential in the Console API. Defaults to metadata.name if not specified.
	// +kubebuilder:validation:Optional
	Name *string `json:"name,omitempty"`

	// Description is a human-readable explanation of what this credential grants, shown to requesters and approvers.
	// +kubebuilder:validation:Optional
	Description *string `json:"description,omitempty"`

	// GroupName is the group an activated request elevates the requester with, it must be named plrl:jit:{name}.
	// Bind it in Console policy bindings, and with RoleBindings or ClusterRoleBindings on the clusters the
	// credential applies to, to define what the credential can do.
	// The group can never have members in the Console, so those bindings stay inert until a request
	// for this credential is approved and activated.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Pattern=`^plrl:jit:[a-zA-Z0-9][a-zA-Z0-9._:-]*$`
	GroupName string `json:"groupName"`

	// Duration is how long an activated request (and any jwt it returns) lasts, e.g. 30m.
	// The Console caps it at its configured maximum (1h by default).
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Duration string `json:"duration"`

	// ApprovalsRequired is how many distinct approvers must approve a request. Defaults to 1 in the Console.
	// +kubebuilder:validation:Optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=10
	ApprovalsRequired *int64 `json:"approvalsRequired,omitempty"`

	// AllowAdminSelfApproval controls whether an admin may approve their own request. Defaults to false.
	// +kubebuilder:validation:Optional
	AllowAdminSelfApproval *bool `json:"allowAdminSelfApproval,omitempty"`

	// SudoRequired controls whether the requester must log in again (sudo mode) to activate an approved request.
	// Defaults to true. Service accounts can't do that, so set it to false for a credential they should be able to
	// use, e.g. from a CI job. They can then request it for a cluster if requestBindings allow them to.
	// Approving a request always requires a person in sudo mode.
	// +kubebuilder:validation:Optional
	SudoRequired *bool `json:"sudoRequired,omitempty"`

	// ProjectRef limits the clusters a request can name to also get a jwt to those in this Project, further
	// narrowed by tags and clusterRefs if those are set as well. With none of projectRef, tags and clusterRefs
	// set, the credential only elevates Console permissions.
	// The controller waits until the referenced Project has been synchronized with the Console API.
	// +kubebuilder:validation:Optional
	ProjectRef *corev1.ObjectReference `json:"projectRef,omitempty"`

	// Tags limit the clusters a request can name to also get a jwt to those carrying all of these tags
	// (a map of tag name to value), within projectRef and clusterRefs if those are set as well. With none of
	// projectRef, tags and clusterRefs set, the credential only elevates Console permissions.
	// +kubebuilder:validation:Optional
	Tags map[string]string `json:"tags,omitempty"`

	// ClusterRefs limits the clusters a request can name to also get a jwt to these Cluster resources, and
	// only to those of them that also match projectRef and tags if those are set as well. With none of
	// projectRef, tags and clusterRefs set, the credential only elevates Console permissions.
	// If a reference does not specify a namespace, the namespace of this resource is used.
	// The controller waits until every referenced Cluster has been synchronized with the Console API.
	// +kubebuilder:validation:Optional
	ClusterRefs []corev1.ObjectReference `json:"clusterRefs,omitempty"`

	// RequestBindings define the users and groups who can request this credential.
	// +kubebuilder:validation:Optional
	RequestBindings []Binding `json:"requestBindings,omitempty"`

	// ApproveBindings define the users and groups who can approve requests for this credential.
	// +kubebuilder:validation:Optional
	ApproveBindings []Binding `json:"approveBindings,omitempty"`

	// Reconciliation settings for this resource.
	// Controls drift detection and reconciliation intervals.
	// +kubebuilder:validation:Optional
	Reconciliation *Reconciliation `json:"reconciliation,omitempty"`
}
