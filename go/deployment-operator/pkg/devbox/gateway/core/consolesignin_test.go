package core

import (
	"context"
	"testing"

	"github.com/pluralsh/plural/go/deployment-operator/api/v1alpha1"
)

// whether the applied egress policy injects a credential on the console host
func consoleInjects(t *testing.T, h *harness) bool {
	t.Helper()
	p := h.ate.Policy(testAtespace, "dbx-inst-1")
	if p == nil {
		t.Fatal("no egress policy applied")
	}
	for _, r := range p.GetRules() {
		if https := r.GetHttps(); https != nil {
			for _, host := range https.GetHostnames() {
				if host == "console.example.com" {
					return len(https.GetEffects().GetReplaceHeaders()) > 0
				}
			}
		}
	}
	t.Fatal("no console rule in the egress policy")
	return false
}

func TestRunnerConsoleSignInReappliesEgress(t *testing.T) {
	h := newHarness(t, nil)
	inst := h.running("inst-1")
	ctx := context.Background()
	if !consoleInjects(t, h) {
		t.Fatal("by default egress injects the instance's console credential")
	}

	// an edit to the DevboxRunner, which live instances pick up
	set := func(enabled bool) {
		runners := h.g.deps.Runners.(StaticRunners)
		edited := *runners[testRunner]
		edited.ConsoleSignIn = enabled
		runners[testRunner] = &edited
		if err := h.g.refreshEgress(ctx, inst); err != nil {
			t.Fatal(err)
		}
	}

	set(true)
	if consoleInjects(t, h) {
		t.Fatal("with console sign-in egress leaves the console host to authz")
	}
	info, err := h.g.ResolveActor(ctx, testAtespace+"/dbx-inst-1")
	if err != nil || !info.ConsoleSignIn {
		t.Fatalf("ResolveActor = %+v, %v", info, err)
	}

	set(false)
	if !consoleInjects(t, h) {
		t.Fatal("turning it off injects again")
	}
}

func TestRunnerFromCRDConsoleSignIn(t *testing.T) {
	if RunnerFromCRD(&v1alpha1.DevboxRunner{}).ConsoleSignIn {
		t.Fatal("console sign-in is on by default")
	}
	if !RunnerFromCRD(&v1alpha1.DevboxRunner{Spec: v1alpha1.DevboxRunnerSpec{ConsoleSignIn: new(true)}}).ConsoleSignIn {
		t.Fatal("spec.consoleSignIn isn't read")
	}
}
