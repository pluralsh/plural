package controller

import (
	"slices"
	"testing"
	"time"

	. "github.com/onsi/gomega"
	"github.com/samber/lo"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/pluralsh/plural/go/deployment-operator/api/v1alpha1"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/substrate/ateapi"
)

func TestValidateDevboxRepositories(t *testing.T) {
	g := NewWithT(t)
	runner := &v1alpha1.DevboxRunner{Spec: v1alpha1.DevboxRunnerSpec{
		Repositories: []v1alpha1.DevboxRepository{{URL: "https://github.com/pluralsh/console"}},
	}}
	g.Expect(validateDevboxRepositories(runner)).To(Succeed(), "an empty allowlist allows every repository")

	runner.Spec.AllowedRepositories = []string{"github.com/pluralsh/console.git"}
	g.Expect(validateDevboxRepositories(runner)).To(Succeed())

	runner.Spec.AllowedRepositories = []string{"github.com/pluralsh/plural"}
	g.Expect(validateDevboxRepositories(runner)).To(MatchError(ContainSubstring("isn't on allowedRepositories")))

	runner.Spec.AllowedRepositories = nil
	runner.Spec.Repositories = append(runner.Spec.Repositories, v1alpha1.DevboxRepository{URL: "https://GitHub.com/pluralsh/console.git"})
	g.Expect(validateDevboxRepositories(runner)).To(MatchError(ContainSubstring("listed twice")))
}

func TestEffectiveRepositoriesAddAllowedRepositories(t *testing.T) {
	g := NewWithT(t)
	spec := v1alpha1.DevboxRunnerSpec{
		Repositories: []v1alpha1.DevboxRepository{{URL: "https://github.com/pluralsh/console", Branch: lo.ToPtr("master")}},
		AllowedRepositories: []string{
			"github.com/PluralSh/console.git",
			"github.com/pluralsh/Plural",
			"https://token@gitlab.example.com/team/svc.git",
			"git@github.com:pluralsh/deployment-operator.git",
			"github.com/pluralsh/plural",
			"github.com",
		},
	}
	g.Expect(spec.EffectiveRepositories()).To(Equal([]v1alpha1.DevboxRepository{
		{URL: "https://github.com/pluralsh/console", Branch: lo.ToPtr("master")},
		{URL: "https://github.com/pluralsh/Plural"},
		{URL: "https://gitlab.example.com/team/svc.git"},
		{URL: "https://github.com/pluralsh/deployment-operator.git"},
	}), "listed repositories keep their branch; allowed ones are added once, and a bare host is skipped")
	g.Expect(validateDevboxRepositories(&v1alpha1.DevboxRunner{Spec: spec})).To(Succeed())

	spec.Repositories = nil
	g.Expect(spec.HasGoldenBootWork()).To(BeTrue(), "allowed repositories alone give the golden boot work")
	runner := &v1alpha1.DevboxRunner{ObjectMeta: metav1.ObjectMeta{Name: "platform"}, Spec: spec}
	policy := devboxGoldenEgressPolicy(runner)
	g.Expect(lo.ContainsBy(policy.Rules, func(r *ateapi.EgressRule) bool {
		return lo.Contains(r.GetHttps().GetHostnames(), "gitlab.example.com") && r.GetHttps().GetEffects() != nil
	})).To(BeTrue(), "the golden boot gets credentials for allowed repositories' hosts")
}

func TestDevboxGoldenEgressPolicy(t *testing.T) {
	g := NewWithT(t)
	runner := &v1alpha1.DevboxRunner{ObjectMeta: metav1.ObjectMeta{Name: "platform"}}
	g.Expect(devboxGoldenEgressPolicy(runner)).To(BeNil(), "nothing to do at golden boot needs no egress")

	runner.Spec.Repositories = []v1alpha1.DevboxRepository{{URL: "https://github.com/pluralsh/console"}}
	runner.Spec.HTTPAllowlist = []v1alpha1.DevboxHTTPAllowlistEntry{{Host: "GitHub.com"}, {Host: "example.com"}}
	policy := devboxGoldenEgressPolicy(runner)
	g.Expect(policy).NotTo(BeNil())

	hosts := map[string]int{}
	for _, r := range policy.Rules {
		for _, h := range r.GetHttps().GetHostnames() {
			hosts[h]++
		}
	}
	g.Expect(hosts["github.com"]).To(Equal(1), "the SCM rule wins over the allowlist entry")
	g.Expect(hosts).To(HaveKey("api.github.com"))
	g.Expect(hosts).To(HaveKey("example.com"))

	scm, ok := lo.Find(policy.Rules, func(r *ateapi.EgressRule) bool {
		return lo.Contains(r.GetHttps().GetHostnames(), "github.com")
	})
	g.Expect(ok).To(BeTrue())
	g.Expect(scm.Https.Effects.ReplaceHeaders).To(HaveLen(2))
	g.Expect(scm.Https.Effects.ReplaceHeaders[0].CredentialUri).To(Equal("ate-secret://plural.sh/instances/golden.platform/scm/github.com"))
	g.Expect(scm.Https.Effects.ReplaceHeaders[1].CredentialUri).To(Equal("ate-secret://plural.sh/instances/golden.platform/scm-token/github.com"))

	passthrough := lo.FlatMap(policy.Rules, func(r *ateapi.EgressRule, _ int) []string { return r.GetTlsPassthrough().GetHostnames() })
	g.Expect(passthrough).To(ContainElements("index.crates.io", "registry.npmjs.org", "registry-1.docker.io"), "package servers and OCI registries pass through")
	g.Expect(hosts).NotTo(HaveKey("index.crates.io"))
	g.Expect(hosts).NotTo(HaveKey("registry-1.docker.io"))

	runner.Spec.HTTPAllowlist = append(runner.Spec.HTTPAllowlist, v1alpha1.DevboxHTTPAllowlistEntry{Host: "registry.npmjs.org"})
	policy = devboxGoldenEgressPolicy(runner)
	g.Expect(lo.ContainsBy(policy.Rules, func(r *ateapi.EgressRule) bool {
		return lo.Contains(r.GetHttps().GetHostnames(), "registry.npmjs.org")
	})).To(BeTrue(), "an allowlist entry for a package server takes precedence")
	g.Expect(lo.ContainsBy(policy.Rules, func(r *ateapi.EgressRule) bool {
		return lo.Contains(r.GetTlsPassthrough().GetHostnames(), "registry.npmjs.org")
	})).To(BeFalse(), "Substrate rejects two rules on one host and port")

	g.Expect(policy.Rules).To(ContainElement(&ateapi.EgressRule{Http: &ateapi.HttpRule{
		Hostnames: []string{"deb.debian.org", "security.debian.org"}, Ports: &ateapi.Ports{Numbers: []int32{80}},
	}}), "apt's default plain-HTTP sources")
	runner.Spec.HTTPAllowlist = append(runner.Spec.HTTPAllowlist, v1alpha1.DevboxHTTPAllowlistEntry{Host: "mirror.example.com", Cleartext: lo.ToPtr(true)})
	policy = devboxGoldenEgressPolicy(runner)
	g.Expect(lo.ContainsBy(policy.Rules, func(r *ateapi.EgressRule) bool {
		return lo.Contains(r.GetHttp().GetHostnames(), "mirror.example.com") && slices.Equal(r.GetHttp().GetPorts().GetNumbers(), []int32{80})
	})).To(BeTrue(), "a cleartext entry defaults to port 80")

	runner.Spec.AllowPublicEgress = lo.ToPtr(true)
	policy = devboxGoldenEgressPolicy(runner)
	g.Expect(policy.Rules).To(ContainElements(
		&ateapi.EgressRule{TlsPassthrough: &ateapi.TlsPassthroughRule{Hostnames: []string{"*"}, Ports: &ateapi.Ports{Numbers: []int32{443}}}},
		&ateapi.EgressRule{Http: &ateapi.HttpRule{Hostnames: []string{"*"}, Ports: &ateapi.Ports{Numbers: []int32{80}}}},
	))
	g.Expect(lo.ContainsBy(policy.Rules, func(r *ateapi.EgressRule) bool {
		return lo.Contains(r.GetHttps().GetHostnames(), "github.com") && r.GetHttps().GetEffects() != nil
	})).To(BeTrue(), "the SCM rule still injects credentials")
}

func TestDevboxGoldenAntigravity(t *testing.T) {
	g := NewWithT(t)
	runner := &v1alpha1.DevboxRunner{}
	runner.Spec.Agents = []v1alpha1.DevboxAgent{{Type: v1alpha1.DevboxAgentGemini}}
	g.Expect(devboxGoldenEgressPolicy(runner)).To(BeNil())
	runner.Spec.Agents = append(runner.Spec.Agents, v1alpha1.DevboxAgent{Type: v1alpha1.DevboxAgentAgy})
	g.Expect(runner.Spec.HasGoldenBootWork()).To(BeTrue())
	hasStorage := func() bool {
		policy := devboxGoldenEgressPolicy(runner)
		return policy != nil && lo.ContainsBy(policy.Rules, func(r *ateapi.EgressRule) bool {
			return lo.Contains(r.GetTlsPassthrough().GetHostnames(), "storage.googleapis.com")
		})
	}
	g.Expect(hasStorage()).To(BeTrue())
	policy := devboxGoldenEgressPolicy(runner)
	g.Expect(policy.Rules).To(HaveLen(1))
	g.Expect(policy.Rules[0].GetTlsPassthrough().GetHostnames()).To(Equal([]string{"storage.googleapis.com"}))
	runner.Spec.PackageServers = &v1alpha1.DevboxPackageServers{Go: lo.ToPtr(false)}
	g.Expect(hasStorage()).To(BeFalse(), "a restricted runner does not gain access to Google Storage")
	g.Expect(devboxGoldenEgressPolicy(runner)).To(BeNil())
	runner.Spec.HTTPAllowlist = []v1alpha1.DevboxHTTPAllowlistEntry{{Host: "storage.googleapis.com", Passthrough: lo.ToPtr(true)}}
	g.Expect(hasStorage()).To(BeTrue())
	runner.Spec.HTTPAllowlist = []v1alpha1.DevboxHTTPAllowlistEntry{{Host: "*.googleapis.com"}}
	runner.Spec.AllowPublicEgress = lo.ToPtr(true)
	policy = devboxGoldenEgressPolicy(runner)
	g.Expect(policy.Rules).To(HaveLen(1))
	g.Expect(policy.Rules[0].GetHttps().GetHostnames()).To(Equal([]string{"storage.googleapis.com"}))
}

func TestDevboxGoldenBootTimeout(t *testing.T) {
	g := NewWithT(t)
	spec := v1alpha1.DevboxRunnerSpec{}
	g.Expect(spec.HasGoldenBootWork()).To(BeFalse())
	g.Expect(spec.GoldenBootTimeout()).To(Equal(v1alpha1.DevboxDefaultBootstrapTimeout))

	spec.BootstrapScript = lo.ToPtr("make deps")
	spec.BootstrapTimeout = &metav1.Duration{Duration: 3 * time.Hour}
	g.Expect(spec.HasGoldenBootWork()).To(BeTrue())
	g.Expect(spec.GoldenBootTimeout()).To(Equal(v1alpha1.DevboxMaxBootstrapTimeout), "Substrate caps the wakeup probe at an hour")
}
