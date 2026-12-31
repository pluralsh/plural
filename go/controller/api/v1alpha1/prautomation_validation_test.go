package v1alpha1_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"

	"github.com/pluralsh/plural/go/controller/api/v1alpha1"
)

// TestPrAutomationRegexValidation applies PrAutomations to a real API server with the generated CRD: their regexes
// are compiled with Go's RE2 when a pull request is created, so the CRD's CEL rules compile them with RE2 too, and an
// invalid one must be rejected on apply rather than fail every pull request later.
func TestPrAutomationRegexValidation(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS isn't set (make test sets it)")
	}
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "config", "crd", "bases")},
		ErrorIfCRDPathMissing: true,
	}
	// Without a default route (sandboxed CI) kube-apiserver can't pick an advertise address on its own.
	env.ControlPlane.GetAPIServer().Configure().Set("advertise-address", "127.0.0.1")
	cfg, err := env.Start()
	if err != nil {
		t.Fatalf("starting envtest: %v", err)
	}
	t.Cleanup(func() { _ = env.Stop() })
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	c, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}

	n := 0
	apply := func(updates *v1alpha1.PrAutomationUpdateConfiguration) error {
		n++
		pra := &v1alpha1.PrAutomation{
			ObjectMeta: metav1.ObjectMeta{Name: "pra-" + string(rune('a'+n)), Namespace: "default"},
			Spec: v1alpha1.PrAutomationSpec{
				ScmConnectionRef: corev1.ObjectReference{Name: "github"},
				Updates:          updates,
			},
		}
		return c.Create(context.Background(), pra)
	}
	rejected := func(t *testing.T, err error, want string) {
		t.Helper()
		if err == nil {
			t.Fatal("an invalid regex was accepted")
		}
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("rejected without saying why (want %q): %v", want, err)
		}
	}

	t.Run("valid regexes are accepted", func(t *testing.T) {
		err := apply(&v1alpha1.PrAutomationUpdateConfiguration{
			Files:   []*string{ptr.To(`.*\.ya?ml$`)},
			Regexes: []*string{ptr.To(`image: (.*)`), ptr.To(`version: "?([0-9.]+)"?`)},
			RegexReplacements: []v1alpha1.RegexReplacement{
				{Regex: `tag: (.*)`, File: "values.yaml", Replacement: "tag: v2"},
				// templated: only checked once rendered, at pull request time
				{Regex: `{{ context.key }}: (.*`, File: "values.yaml", Replacement: "x"},
			},
		})
		if err != nil {
			t.Fatalf("valid regexes rejected: %v", err)
		}
	})

	t.Run("an unbalanced regex replacement is rejected", func(t *testing.T) {
		// the pattern a user reported as an "unknown error" when invoking their automation
		err := apply(&v1alpha1.PrAutomationUpdateConfiguration{
			RegexReplacements: []v1alpha1.RegexReplacement{{Regex: `(image: (.*)`, File: "values.yaml", Replacement: "x"}},
		})
		rejected(t, err, "regex must be a valid Go (RE2) regular expression")
	})

	t.Run("patterns pull requests template are left until rendered", func(t *testing.T) {
		// `plural pr template` renders regex replacements (whatever templated says) and file patterns before
		// compiling them, so they can only be checked then; regexes aren't templated, so they're always checked
		err := apply(&v1alpha1.PrAutomationUpdateConfiguration{
			Files:             []*string{ptr.To(`{{ context.dir }}/values[.yaml`)},
			RegexReplacements: []v1alpha1.RegexReplacement{{Regex: `{{ x }}: (.*`, File: "values.yaml", Replacement: "x", Templated: ptr.To(false)}},
		})
		if err != nil {
			t.Fatalf("templated patterns rejected before they could be rendered: %v", err)
		}
		err = apply(&v1alpha1.PrAutomationUpdateConfiguration{Regexes: []*string{ptr.To(`{{ x }}: (.*`)}})
		rejected(t, err, "regexes must be valid Go (RE2) regular expressions")
	})

	t.Run("PCRE-only syntax RE2 can't compile is rejected", func(t *testing.T) {
		err := apply(&v1alpha1.PrAutomationUpdateConfiguration{Regexes: []*string{ptr.To(`image: (?=v)(.*)`)}})
		rejected(t, err, "regexes must be valid Go (RE2) regular expressions")
	})

	t.Run("invalid file regexes are rejected", func(t *testing.T) {
		err := apply(&v1alpha1.PrAutomationUpdateConfiguration{Files: []*string{ptr.To(`values[.yaml`)}})
		rejected(t, err, "files must be valid Go (RE2) regular expressions")
	})
}
