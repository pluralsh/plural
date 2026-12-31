package v1alpha1

import (
	"github.com/samber/lo"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	console "github.com/pluralsh/plural/go/client"
)

func init() {
	SchemeBuilder.Register(&FederatedCredentialList{}, &FederatedCredential{})
}

// +kubebuilder:object:root=true

// FederatedCredentialList contains a list of FederatedCredential
type FederatedCredentialList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []FederatedCredential `json:"items"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="ID",type="string",JSONPath=".status.id",description="ID of the FederatedCredential in the Console API."

// FederatedCredential is a way to authenticate users from an external identity provider.
type FederatedCredential struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   FederatedCredentialSpec `json:"spec,omitempty"`
	Status Status                  `json:"status,omitempty"`
}

func (in *FederatedCredential) Diff(hasher Hasher) (changed bool, sha string, err error) {
	currentSha, err := hasher(in.Spec)
	if err != nil {
		return false, "", err
	}

	return !in.Status.IsSHAEqual(currentSha), currentSha, nil
}

// Attributes are what the console is sent.  clusterID is the console's id of spec.kubernetes.cluster, if there is one.
func (in *FederatedCredential) Attributes(userID string, clusterID *string) console.FederatedCredentialAttributes {
	var claimsLike *string
	if in.Spec.ClaimsLike == nil || len(in.Spec.ClaimsLike.Raw) == 0 {
		// If claimsLike is not set, we default to an empty JSON object.
		// This is to ensure that the API can handle it gracefully.
		claimsLike = lo.ToPtr("{}")
	} else {
		claimsLike = lo.ToPtr(string(in.Spec.ClaimsLike.Raw))
	}

	attributes := console.FederatedCredentialAttributes{
		Issuer: lo.EmptyableToPtr(in.Spec.Issuer),
		// Always sent so removing spec.aud clears it in Console; "" is stored as unset.
		Aud:        lo.ToPtr(in.Spec.Aud),
		Scopes:     lo.ToSlicePtr(in.Spec.Scopes),
		ClaimsLike: claimsLike,
		UserID:     userID,
	}

	if in.Spec.Kubernetes != nil && clusterID != nil {
		attributes.Kubernetes = &console.FederatedCredentialKubernetesAttributes{
			ClusterID:      *clusterID,
			Namespace:      in.Spec.Kubernetes.Namespace,
			ServiceAccount: in.Spec.Kubernetes.ServiceAccount,
		}
	}

	return attributes
}

func (in *FederatedCredential) SetCondition(condition metav1.Condition) {
	meta.SetStatusCondition(&in.Status.Conditions, condition)
}

// FederatedCredentialSpec defines the desired state of FederatedCredential.
// +kubebuilder:validation:XValidation:rule="has(self.issuer) || has(self.kubernetes)",message="set issuer, or kubernetes for a service account of a cluster"
type FederatedCredentialSpec struct {
	// Issuer is the URL of the identity provider that issues the tokens. Leave it out for a service account of a
	// cluster (kubernetes), whose issuer is the cluster's.
	// +kubebuilder:validation:Optional
	Issuer string `json:"issuer,omitempty"`

	// Kubernetes makes the credential one for a service account of a cluster, whose projected tokens are exchanged for
	// the user's. The keys verifying them are read from the cluster's apiserver by the console, always through KAS, whether
	// it is the management cluster or not, so the cluster has to be one with a deployment operator.
	// +kubebuilder:validation:Optional
	Kubernetes *FederatedCredentialKubernetes `json:"kubernetes,omitempty"`

	// Audience is the expected aud of tokens exchanged with this credential. When unset, any audience is accepted. When set, the token aud must equal this value, or include it when aud is a list.
	// +kubebuilder:validation:Optional
	Aud string `json:"aud,omitempty"`

	// Scopes are the scopes that the credential will request from the identity provider.
	// +kubebuilder:validation:Optional
	Scopes []string `json:"scopes,omitempty"`

	// ClaimsLike is a JSON expression that matches the claims in the token.
	// All the value strings should be a valid regular expression, which must match the entire claim value.
	//
	// Example:
	// 	...
	//	claimsLike:
	//		sub: "repo:myaccount/myrepo:ref:refs/heads/.*"
	//
	// +kubebuilder:validation:Optional
	ClaimsLike *runtime.RawExtension `json:"claimsLike,omitempty"`

	// User is the user email address that will be authenticated by this credential.
	// +kubebuilder:validation:Required
	User string `json:"user"`

	// Reconciliation settings for this resource.
	// Controls drift detection and reconciliation intervals.
	// +kubebuilder:validation:Optional
	Reconciliation *Reconciliation `json:"reconciliation,omitempty"`
}

// FederatedCredentialKubernetes is a service account of a kubernetes cluster.
type FederatedCredentialKubernetes struct {
	// Cluster is the handle of the cluster the service account is in, as it is known to the Console.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Cluster string `json:"cluster"`

	// Namespace of the service account.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	Namespace string `json:"namespace"`

	// ServiceAccount is the name of the service account.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	ServiceAccount string `json:"serviceAccount"`
}
