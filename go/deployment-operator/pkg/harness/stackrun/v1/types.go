package v1

import (
	"encoding/json"
	"fmt"

	gqlclient "github.com/pluralsh/plural/go/client"
	v1 "github.com/pluralsh/plural/go/deployment-operator/pkg/harness/security/v1"
	"github.com/samber/lo"
)

type StackRun struct {
	ID      string
	Tarball string

	ExecWorkDir *string
	ApprovedAt  *string

	Approval    bool
	ManageState bool
	DryRun      bool

	Variables map[string]interface{}

	Status       gqlclient.StackStatus
	Type         gqlclient.StackType
	Creds        *gqlclient.StackRunBaseFragment_PluralCreds
	StateUrls    *gqlclient.StackRunBaseFragment_StateUrls
	PolicyEngine *gqlclient.PolicyEngineFragment

	Steps       []*gqlclient.RunStepFragment
	Files       []*gqlclient.StackFileFragment
	Environment []*gqlclient.StackEnvironmentFragment
	// ProxyEnv points the run's tools at the proxy which supplies their console credentials, see UseProxy
	ProxyEnv []string

	Parallelism  *int64
	Parallel     *int64
	Refresh      *bool
	ApproveEmpty *bool
	Tofu         bool
	RunAll       bool

	PulumiStack      *string
	PulumiBackendURL *string
	Deleted          bool

	InventoryFile *string
	PlaybookFile  *string
	SSHKeyFile    *string
	ConfigFile    *string

	ConsoleURL   string
	ConsoleToken string
}

func (in *StackRun) MaxSeverity() int {
	if in.PolicyEngine == nil || in.PolicyEngine.MaxSeverity == nil {
		return -1
	}

	return v1.SeverityInt(*in.PolicyEngine.MaxSeverity)
}

func (in *StackRun) FromStackRunBaseFragment(fragment *gqlclient.StackRunBaseFragment) *StackRun {
	run := &StackRun{
		ID:           fragment.ID,
		Status:       fragment.Status,
		Type:         fragment.Type,
		Tarball:      fragment.Tarball,
		Steps:        fragment.Steps,
		Files:        fragment.Files,
		Environment:  fragment.Environment,
		Approval:     fragment.Approval != nil && *fragment.Approval,
		ApprovedAt:   fragment.ApprovedAt,
		ExecWorkDir:  fragment.Workdir,
		ManageState:  fragment.ManageState != nil && *fragment.ManageState,
		Creds:        fragment.PluralCreds,
		StateUrls:    fragment.StateUrls,
		Variables:    fragment.Variables,
		PolicyEngine: fragment.PolicyEngine,
		DryRun:       fragment.DryRun,
		Deleted:      fragment.Stack != nil && fragment.Stack.DeletedAt != nil,
	}

	if fragment.PluralCreds != nil {
		run.ConsoleURL = lo.FromPtr(fragment.PluralCreds.URL)
		run.ConsoleToken = lo.FromPtr(fragment.PluralCreds.Token)
	}

	if tf := fragment.Configuration.Terraform; tf != nil {
		run.Tofu = lo.FromPtr(tf.Tofu)
		run.Parallelism = tf.Parallelism
		run.Refresh = tf.Refresh
		run.ApproveEmpty = tf.ApproveEmpty
	}
	if tg := fragment.Configuration.Terragrunt; tg != nil {
		run.Parallelism = tg.Parallelism
		run.Refresh = tg.Refresh
		run.ApproveEmpty = tg.ApproveEmpty
		run.RunAll = tg.RunAll != nil && *tg.RunAll
	}
	if pl := fragment.Configuration.Pulumi; pl != nil {
		run.Parallel = pl.Parallel
		run.Refresh = pl.Refresh
		run.ApproveEmpty = pl.ApproveEmpty
		run.PulumiStack = pl.Stack
		run.PulumiBackendURL = pl.BackendURL
	}
	if ans := fragment.Configuration.Ansible; ans != nil {
		run.InventoryFile = ans.Inventory
		run.PlaybookFile = ans.Playbook
		run.SSHKeyFile = ans.PrivateKeyFile
		run.ConfigFile = ans.ConfigFile
	}

	return run
}

// Endpoint is a loopback proxy to the console, see federation.Proxy.
type Endpoint interface {
	Rewrite(rawURL string) string
	// Intercept has the proxy stand in for the hosts of the console urls given, returning the environment which points a
	// tool's https at it, or false if it can't.  The run's own environment is given too, whose proxy and trust settings
	// the proxy follows.
	Intercept(env []string, consoleURLs ...string) ([]string, bool)
}

// UseProxy has the run's tools reach the console through a proxy which supplies their credentials, in place of the tokens
// they were given, which the proxy keeps current.
//
//   - The terraform state backend is configured once for the whole run, as the run, whose token is short lived, so its
//     urls point at the proxy.
//   - Everything else a tool is told about the console stays the console's real url: tools pass it on, the plural
//     terraform provider installs the deployment operator of a cluster it creates with it, and downloads its chart from it.
//     They reach it through the proxy as an https forward proxy (HTTPS_PROXY), which stands in for the console's hosts
//     alone, and are given a placeholder for its token.
//
// A proxy or CA bundle the run configures itself (HTTPS_PROXY, HTTP_PROXY, NO_PROXY, SSL_CERT_FILE) still applies: the
// proxy sends everything on through that proxy, trusting that bundle, and the tools trust it with the proxy's CA added.
// If the proxy can't stand in for the console, the tools are given its url and a real token, which lasts as long as the
// run can.
func (in *StackRun) UseProxy(proxy Endpoint, placeholder string) {
	if in.StateUrls != nil && in.StateUrls.Terraform != nil {
		urls := *in.StateUrls.Terraform
		urls.Address = rewritePtr(proxy, urls.Address)
		urls.Lock = rewritePtr(proxy, urls.Lock)
		urls.Unlock = rewritePtr(proxy, urls.Unlock)

		state := *in.StateUrls
		state.Terraform = &urls
		in.StateUrls = &state
	}

	if in.Creds == nil || in.Creds.URL == nil {
		return
	}

	env, ok := proxy.Intercept(in.environment(), *in.Creds.URL, in.ConsoleURL)
	if !ok {
		return
	}

	in.ProxyEnv = env
	in.ConsoleToken = placeholder
	creds := *in.Creds
	creds.Token = lo.ToPtr(placeholder)
	in.Creds = &creds
}

func (in *StackRun) environment() []string {
	env := make([]string, 0, len(in.Environment))
	for _, e := range in.Environment {
		if e != nil {
			env = append(env, e.Name+"="+e.Value)
		}
	}
	return env
}

func rewritePtr(proxy Endpoint, raw *string) *string {
	if raw == nil {
		return nil
	}
	return lo.ToPtr(proxy.Rewrite(*raw))
}

// Env parses the StackRun.Environment as a list of strings.
// Each entry is of the form "key=value". Automatically adds Plural env vars if creds were configured.
func (in *StackRun) Env() []string {
	env := make([]string, len(in.Environment))

	for i, e := range in.Environment {
		env[i] = fmt.Sprintf("%s=%s", e.Name, e.Value)
	}

	if in.Creds != nil {
		env = append(env, fmt.Sprintf("PLURAL_ACCESS_TOKEN=%s", lo.FromPtr(in.Creds.Token)))
		env = append(env, fmt.Sprintf("PLURAL_CONSOLE_URL=%s", lo.FromPtr(in.Creds.URL)))
	}

	// after the run's own, so they win: the proxy follows the run's proxy and trust settings itself, see UseProxy
	env = append(env, in.ProxyEnv...)

	return appendDefaultHelmCacheHome(env)
}

// Vars parses the StackRun.Variables map as a valid JSON.
func (in *StackRun) Vars() (*string, error) {
	if in.Variables == nil {
		return nil, nil
	}

	data, err := json.Marshal(in.Variables)
	return lo.ToPtr(string(data)), err
}

type Lifecycle string

const (
	LifecyclePreStart  Lifecycle = "pre-start"
	LifecyclePostStart Lifecycle = "post-start"
)

type HookFunction func() error
