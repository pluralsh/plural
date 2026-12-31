package v1alpha1

import (
	console "github.com/pluralsh/plural/go/client"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// SentinelSpec defines the desired state of Sentinel
type SentinelSpec struct {
	// Name of this Sentinel.
	// If not provided, the name from Sentinel.ObjectMeta will be used.
	// +kubebuilder:validation:Optional
	Name *string `json:"name,omitempty"`

	// Description provides a human-readable explanation of what this Sentinel.
	Description *string `json:"description,omitempty"`

	// Crontab defines a schedule at which sentinels will automatically run. Can be left empty to run manually or via the API.
	// Examples: "0 */6 * * *" (every 6 hours), "*/15 * * * *" (every 15 minutes).
	// +kubebuilder:validation:Optional
	Crontab *string `json:"crontab,omitempty"`

	// RepositoryRef references a Git repository.
	// +kubebuilder:validation:Optional
	RepositoryRef *corev1.ObjectReference `json:"repositoryRef,omitempty"`

	// ProjectRef references the project this object belongs to, enabling
	// project-scoped organization and access control.
	// +kubebuilder:validation:Optional
	ProjectRef *corev1.ObjectReference `json:"projectRef,omitempty"`

	// Global allows this sentinel to run in, and read from, clusters in any project. By default it's confined to the
	// clusters of its own project. Marking it global is a fleet-wide permission, so Console only accepts it from someone
	// with global write access. The controller acts with its own credentials, so who may set it on a Sentinel resource is
	// decided by who can create those resources in the cluster.
	// +kubebuilder:validation:Optional
	Global *bool `json:"global,omitempty"`

	// The git location to use for this sentinel.
	Git *GitRef `json:"git,omitempty"`

	Checks []SentinelCheck `json:"checks,omitempty"`

	// Reconciliation settings for this resource.
	// Controls drift detection and reconciliation intervals.
	// +kubebuilder:validation:Optional
	Reconciliation *Reconciliation `json:"reconciliation,omitempty"`
}

type SentinelCheck struct {
	// Type the type of check to run.
	//+kubebuilder:validation:Enum=LOG;KUBERNETES;INTEGRATION_TEST
	Type console.SentinelCheckType `json:"type"`
	// Name the name of the check.
	Name string `json:"name"`
	// RuleFile the rule file to use for this check.
	RuleFile *string `json:"ruleFile,omitempty"`
	// Configuration the configuration to use for this check.
	Configuration *SentinelCheckConfiguration `json:"configuration,omitempty"`
}

type SentinelCheckConfiguration struct {
	// the log configuration to use for this check
	Log *SentinelCheckLogConfiguration `json:"log,omitempty"`
	// the kubernetes configuration to use for this check
	Kubernetes *SentinelCheckKubernetesConfiguration `json:"kubernetes,omitempty"`

	// the integration test configuration to use for this check
	IntegrationTest *SentinelCheckIntegrationTestConfiguration `json:"integrationTest,omitempty"`
}

type SentinelCheckIntegrationTestConfiguration struct {
	// the test output format of the job
	//+kubebuilder:validation:Required
	//+kubebuilder:validation:Enum=PLAINTEXT;JUNIT
	Format console.SentinelRunJobFormat `json:"format"`

	// The job to run for this check. We expect there to at least be one container named `default` that includes the sentinel go test code.  It's also recommended to not allow retries on the job.
	// +kubebuilder:validation:Optional
	Job *JobSpec `json:"jobSpec,omitempty"`

	// the configuration for the gotestsum test runner for this check
	//+kubebuilder:validation:Optional
	Gotestsum *SentinelCheckGotestsumConfiguration `json:"gotestsum,omitempty"`

	// the distro to run the check on
	//+kubebuilder:validation:Enum=GENERIC;EKS;AKS;GKE;RKE;K3S;OPENSHIFT
	//+kubebuilder:validation:Optional
	Distro *console.ClusterDistro `json:"distro,omitempty"`

	// the cluster tags to select where to run this job
	// +kubebuilder:validation:Optional
	Tags map[string]string `json:"tags,omitempty"`

	// RerunFailures when true, failed tests will be rerun (e.g. to reduce flakiness). Defaults to false.
	// +kubebuilder:validation:Optional
	RerunFailures *bool `json:"rerunFailures,omitempty"`

	// RerunFailuresCount is the number of times to rerun failed tests when RerunFailures is true. Defaults to 2.
	// +kubebuilder:validation:Optional
	RerunFailuresCount *int64 `json:"rerunFailuresCount,omitempty"`

	// PostrunScript is a script to run after the integration test job completes.
	// +kubebuilder:validation:Optional
	PostrunScript *string `json:"postrunScript,omitempty"`

	// RepositoryRef references a Git repository to use for this integration test.
	// +kubebuilder:validation:Optional
	RepositoryRef *corev1.ObjectReference `json:"repositoryRef,omitempty"`

	// The git location to use for this integration test.
	// +kubebuilder:validation:Optional
	Git *GitRef `json:"git,omitempty"`

	// Default configures default test cases and global behavior (e.g. namespace labels and annotations for created resources).
	// +kubebuilder:validation:Optional
	Default *SentinelCheckIntegrationTestDefault `json:"default,omitempty"`

	// A list of custom test cases to run for this check.  These can provide yaml-configurable targeted cases of things like coredns, load balancers, pvcs, etc.
	// +kubebuilder:validation:Optional
	Cases []SentinelCheckIntegrationTestCase `json:"cases,omitempty"`
}

// SentinelCheckIntegrationTestDefault configures default integration test behavior: built-in test cases and labels/annotations applied to created namespaces and deployments.
type SentinelCheckIntegrationTestDefault struct {
	// Ignore disables default integration test cases, useful if you'd prefer to just use custom test cases exclusively.
	// +kubebuilder:validation:Optional
	Ignore *bool `json:"ignore,omitempty"`

	// NamespaceLabels labels to apply to created namespaces (test cases run in temporary namespaces to ensure cleanup is seamless).
	// +kubebuilder:validation:Optional
	NamespaceLabels map[string]string `json:"namespaceLabels,omitempty"`

	// NamespaceAnnotations annotations to apply to created namespaces (test cases run in temporary namespaces to ensure cleanup is seamless).
	// +kubebuilder:validation:Optional
	NamespaceAnnotations map[string]string `json:"namespaceAnnotations,omitempty"`

	// Registry container image registry for test deployments.  Image names an tags will still be preserved
	// +kubebuilder:validation:Optional
	Registry *string `json:"registry,omitempty"`

	// ResourceAnnotations annotations to apply to test resources within a namespace (this is useful if you need to sidestep policy enforcement for test resources).
	// +kubebuilder:validation:Optional
	ResourceAnnotations map[string]string `json:"resourceAnnotations,omitempty"`

	// ResourceLabels labels to apply to test resources within a namespace (this is useful if you need to sidestep policy enforcement for test resources).
	// +kubebuilder:validation:Optional
	ResourceLabels map[string]string `json:"resourceLabels,omitempty"`
}

type SentinelCheckIntegrationTestCase struct {
	// Type the type of test case to run
	//+kubebuilder:validation:Enum=COREDNS;LOADBALANCER;RAW;PVC
	Type console.SentinelIntegrationTestCaseType `json:"type"`

	// Name the name of the test case
	Name string `json:"name"`

	// Coredns the coredns configuration to use for this test case
	//+kubebuilder:validation:Optional
	Coredns *SentinelCheckIntegrationTestCaseCoredns `json:"coredns,omitempty"`

	// Loadbalancer the load balancer configuration to use for this test case
	//+kubebuilder:validation:Optional
	Loadbalancer *SentinelCheckIntegrationTestCaseLoadbalancer `json:"loadbalancer,omitempty"`

	// PVC the pvc configuration to use for this test case
	//+kubebuilder:validation:Optional
	PVC *SentinelCheckIntegrationTestCasePVC `json:"pvc,omitempty"`

	// Raw the raw configuration to use for this test case
	//+kubebuilder:validation:Optional
	Raw *SentinelCheckIntegrationTestCaseRaw `json:"raw,omitempty"`
}

type SentinelCheckIntegrationTestCaseRaw struct {
	// Yaml the yaml to use for this test case
	Yaml runtime.RawExtension `json:"yaml"`
	// ExpectedResult the expected result of the test case
	//+kubebuilder:validation:Enum=SUCCESS;FAILED
	//+kubebuilder:validation:Optional
	ExpectedResult *console.SentinelRawResult `json:"expectedResult,omitempty"`
}

type SentinelCheckIntegrationTestCaseCoredns struct {
	// DialFqdns the fqdns to dial for this test case
	DialFqdns []string `json:"dialFqdns,omitempty"`

	// Delay the delay to use before dialing the fqdns for this test case (should be a duration string like "10s", "1m", "1h", "1d")
	//+kubebuilder:validation:Optional
	Delay *string `json:"delay,omitempty"`

	// Retries the retries to use for this test case
	//+kubebuilder:validation:Optional
	Retries *int64 `json:"retries,omitempty"`
}

type SentinelCheckIntegrationTestCasePVC struct {
	// NamePrefix the name prefix to use for this test case
	NamePrefix string `json:"namePrefix"`
	// Size the size of the pvc to use for this test case
	Size string `json:"size"`
	// StorageClass the storage class to use for this test case
	StorageClass string `json:"storageClass"`
}

type SentinelCheckIntegrationTestCaseLoadbalancer struct {
	// the namespace to use for this test case
	Namespace string `json:"namespace"`
	// NamePrefix the name prefix to use for this test case
	NamePrefix string `json:"namePrefix"`
	// the annotations to use for this test case
	Annotations map[string]string `json:"annotations,omitempty"`
	// the labels to use for this test case
	Labels map[string]string `json:"labels,omitempty"`

	// DNSProbe the dns probe configuration to use for this test case.  Useful if you want to verify extenal dns behavior attached to this load balancer service.
	//+kubebuilder:validation:Optional
	DNSProbe *SentinelCheckIntegrationTestCaseDNSProbe `json:"dnsProbe,omitempty"`
}

type SentinelCheckIntegrationTestCaseDNSProbe struct {
	// Fqdn the fqdn to probe for this test case
	Fqdn string `json:"fqdn"`

	// Delay the delay to use before probing the fqdn for this test case (should be a duration string like "10s", "1m", "1h", "1d")
	//+kubebuilder:validation:Optional
	Delay *string `json:"delay,omitempty"`

	// Retries the retries to use for this test case
	//+kubebuilder:validation:Optional
	Retries *int64 `json:"retries,omitempty"`
}

type SentinelCheckGotestsumConfiguration struct {
	// the value of the p flag for gotestsum
	//+kubebuilder:validation:Optional
	P *string `json:"p,omitempty"`
	// the value of the parallel flag for gotestsum
	//+kubebuilder:validation:Optional
	Parallel *string `json:"parallel,omitempty"`
}

type SentinelCheckLogConfiguration struct {
	// Namespaces the namespaces to run the query against.
	Namespaces []*string `json:"namespaces,omitempty"`
	// Query a search query this will run against the logs.
	Query string `json:"query"`
	// ClusterRef the cluster to run the query against.
	ClusterRef *corev1.ObjectReference `json:"clusterRef,omitempty"`
	// Duration of the log analysis run.
	Duration string `json:"duration"`
	// Facets the log facets to run the query against.
	Facets map[string]string `json:"facets,omitempty"`
}

type SentinelCheckKubernetesConfiguration struct {
	// Group to use when fetching this resource.
	Group *string `json:"group,omitempty"`
	// Version the api version to use when fetching this resource.
	Version string `json:"version"`
	// Kind the kind to use when fetching this resource.
	Kind string `json:"kind"`
	// Name to use when fetching this resource.
	Name string `json:"name"`
	// Namespace to use when fetching this resource
	Namespace *string `json:"namespace,omitempty"`
	// ClusterRef the cluster to run the query against
	//+kubebuilder:validation:Required
	ClusterRef corev1.ObjectReference `json:"clusterRef"`
}

//+kubebuilder:object:root=true
//+kubebuilder:subresource:status
//+kubebuilder:resource:scope=Namespaced
//+kubebuilder:printcolumn:name="ID",type="string",JSONPath=".status.id",description="ID of the ServiceAccount in the Console API."

// Sentinel is the Schema for the sentinels API
type Sentinel struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   SentinelSpec `json:"spec,omitempty"`
	Status Status       `json:"status,omitempty"`
}

//+kubebuilder:object:root=true

// SentinelList contains a list of Sentinel
type SentinelList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Sentinel `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Sentinel{}, &SentinelList{})
}

// ConsoleID implements NamespacedPluralResource interface
func (s *Sentinel) ConsoleID() *string {
	return s.Status.ID
}

// ConsoleName implements NamespacedPluralResource interface
func (s *Sentinel) ConsoleName() string {
	if s.Spec.Name != nil && len(*s.Spec.Name) > 0 {
		return *s.Spec.Name
	}

	return s.Name
}

func (s *Sentinel) SetCondition(condition metav1.Condition) {
	meta.SetStatusCondition(&s.Status.Conditions, condition)
}
