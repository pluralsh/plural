package v1alpha1

import (
	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	console "github.com/pluralsh/plural/go/client"
)

func init() {
	SchemeBuilder.Register(&ServiceAccount{}, &ServiceAccountList{})
}

// +kubebuilder:object:root=true

// ServiceAccountList contains a list of ServiceAccount resources.
type ServiceAccountList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []ServiceAccount `json:"items"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="ID",type="string",JSONPath=".status.id",description="ID of the ServiceAccount in the Console API."
// +kubebuilder:printcolumn:name="READONLY",type="boolean",JSONPath=".status.readonly",description="Flag indicating if the object is read-only"

// ServiceAccount provides a programmatic identity for automated processes and tools to interact
// with the Plural Console API. Unlike user accounts, service accounts are designed for non-human
// authentication and can be scoped to specific APIs and resources for secure, limited access.
// This enables to authenticate and perform operations within defined permissions boundaries.
type ServiceAccount struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Spec defines the desired state of the ServiceAccount, including email identity
	// and scope restrictions for API access control.
	// +kubebuilder:validation:Required
	Spec ServiceAccountSpec `json:"spec"`

	// Status represents the current state of this ServiceAccount resource.
	// +kubebuilder:validation:Optional
	Status Status `json:"status,omitempty"`
}

// SetReadOnlyStatus sets the read-only status of the ServiceAccount.
func (in *ServiceAccount) SetReadOnlyStatus(readOnly bool) {
	in.Status.ReadOnly = readOnly
}

// ConsoleID returns an ID used in Console API.
func (in *ServiceAccount) ConsoleID() *string {
	return in.Status.ID
}

// ConsoleName returns a name used in Console API.
func (in *ServiceAccount) ConsoleName() string {
	return in.Name
}

func (in *ServiceAccount) Attributes(assumeBindings []*console.PolicyBindingAttributes) console.ServiceAccountAttributes {
	attrs := console.ServiceAccountAttributes{
		Name:           lo.ToPtr(in.ConsoleName()),
		Email:          &in.Spec.Email,
		AllowedScopes:  in.Spec.AllowedScopes,
		AssumeBindings: assumeBindings,
	}

	return attrs
}

func (in *ServiceAccount) TokenSecretNamespace() string {
	if in.Spec.TokenSecretRef != nil && in.Spec.TokenSecretRef.Namespace != "" {
		return in.Spec.TokenSecretRef.Namespace
	}

	if in.Namespace != "" {
		return in.Namespace
	}

	return "default"
}

func (in *ServiceAccount) Diff(hasher Hasher) (changed bool, sha string, err error) {
	currentSha, err := hasher(in.Spec)
	if err != nil {
		return false, "", err
	}

	return !in.Status.IsSHAEqual(currentSha), currentSha, nil
}

func (in *ServiceAccount) SetCondition(condition metav1.Condition) {
	meta.SetStatusCondition(&in.Status.Conditions, condition)
}

// ServiceAccountSpec defines the desired state of the ServiceAccount.
type ServiceAccountSpec struct {
	// Email address that will be bound to this service account for identification
	// and authentication purposes. This email serves as the unique identifier
	// for the service account within the Console API.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:Type:=string
	// +kubebuilder:example:=some@email.com
	Email string `json:"email"`

	// AllowedScopes define the Console API endpoints that can be granted to access
	// tokens created for this service account. An empty list imposes no restriction.
	// +kubebuilder:validation:Optional
	AllowedScopes []string `json:"allowedScopes,omitempty"`

	// Scopes define the access boundaries for this service account, controlling
	// which Console APIs and resources it can interact with. Each scope can restrict
	// access to specific API endpoints and resource identifiers, enabling fine-grained
	// permission control for automated processes.
	// +kubebuilder:validation:Optional
	Scopes []ServiceAccountScope `json:"scopes,omitempty"`

	// TokenExpiry is the TTL of the access token, e.g. 1h, 1d, 1w
	// +kubebuilder:validation:Optional
	TokenExpiry *string `json:"tokenExpiry,omitempty"`

	// TokenSecretRef references a Kubernetes secret that should contain the
	// authentication token for this service account. This enables secure storage
	// and management of credentials within the cluster.
	// +kubebuilder:validation:Optional
	TokenSecretRef *corev1.SecretReference `json:"tokenSecretRef,omitempty"`

	// AssumeBindings define which users and groups can assume this service account.
	// +kubebuilder:validation:Optional
	AssumeBindings []Binding `json:"assumeBindings,omitempty"`

	// Reconciliation settings for this resource.
	// Controls drift detection and reconciliation intervals.
	// +kubebuilder:validation:Optional
	Reconciliation *Reconciliation `json:"reconciliation,omitempty"`
}

func (in *ServiceAccountSpec) ScopeAttributes() []*console.ScopeAttributes {
	if in == nil {
		return nil
	}

	return lo.Map(in.Scopes, func(scope ServiceAccountScope, _ int) *console.ScopeAttributes {
		return scope.Attributes()
	})
}

// ServiceAccountScope defines access restrictions for a service account, allowing
// fine-grained control over which Console APIs and resources can be accessed.
// This enables implementing least-privilege principles for automated systems.
type ServiceAccountScope struct {
	// API specifies a single Console API endpoint name that this service account
	// should be scoped to, such as 'service.write' or 'cluster.read'.
	// +kubebuilder:validation:Optional
	// +kubebuilder:example:=service.write
	API *string `json:"api,omitempty"`

	// Apis is a list of Console API endpoint names that this service account
	// should be scoped to.
	// +kubebuilder:validation:Optional
	Apis []string `json:"apis,omitempty"`

	// Identifier specifies a resource ID in the Console API that this service
	// account should be scoped to. Leave blank or use '*' to scope to all resources
	// within the specified API endpoints.
	// +kubebuilder:validation:Optional
	Identifier *string `json:"identifier,omitempty"`

	// Ids is a list of Console API resource IDs that this service account should
	// be scoped to.
	// +kubebuilder:validation:Optional
	Ids []string `json:"ids,omitempty"`
}

func (in *ServiceAccountScope) Attributes() *console.ScopeAttributes {
	return &console.ScopeAttributes{
		API:        in.API,
		Apis:       in.Apis,
		Identifier: in.Identifier,
		Ids:        in.Ids,
	}
}
