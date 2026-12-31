package egress

import (
	"strings"
	"testing"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"

	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/harness"
)

func consoleSignInInstance(enabled bool) *InstanceInfo {
	info := testInstance()
	info.ConsoleHost = "console.example.com"
	info.ConsoleSignIn = enabled
	return info
}

// a console-host request from the box, with extra headers
func consoleRequest(kv ...string) *extprocv3.ProcessingRequest {
	req := requestHeaders(devboxWorker, "POST", "console.example.com", "/gql")
	hs := req.GetRequestHeaders().GetHeaders()
	for i := 0; i+1 < len(kv); i += 2 {
		hs.Headers = append(hs.Headers, &corev3.HeaderValue{Key: kv[i], RawValue: []byte(kv[i+1])})
	}
	return req
}

// the headers a response sets, by name
func setHeaders(t *testing.T, r *extprocv3.ProcessingResponse) map[string]string {
	t.Helper()
	if r.GetImmediateResponse() != nil {
		t.Fatalf("want the request continued, got %v", r.GetImmediateResponse())
	}
	out := map[string]string{}
	for _, h := range r.GetRequestHeaders().GetResponse().GetHeaderMutation().GetSetHeaders() {
		if h.GetAppendAction() != corev3.HeaderValueOption_OVERWRITE_IF_EXISTS_OR_ADD {
			t.Fatalf("%s should overwrite, not append", h.GetHeader().GetKey())
		}
		out[h.GetHeader().GetKey()] = string(h.GetHeader().GetRawValue())
	}
	return out
}

func TestConsoleSignInInjectsOnlyForThePlaceholder(t *testing.T) {
	f := newAuthzFixture(t, consoleSignInInstance(true))

	t.Run("the box's own clients get its console credential", func(t *testing.T) {
		out := f.process(t, consoleRequest("authorization", "Bearer "+harness.PlaceholderKey))
		set := setHeaders(t, out[0])
		if !strings.HasPrefix(set["authorization"], "Bearer tok-") {
			t.Fatalf("authorization = %q, want the instance's console credential", set["authorization"])
		}
		if set[ConsoleInstanceHeader] != "i1" {
			t.Fatalf("instance header = %q", set[ConsoleInstanceHeader])
		}
	})

	t.Run("a sign-in made in the box passes through, tagged", func(t *testing.T) {
		out := f.process(t, consoleRequest("authorization", "Bearer user-session-jwt"))
		set := setHeaders(t, out[0])
		if _, ok := set["authorization"]; ok {
			t.Fatalf("a real sign-in must not be replaced, got %q", set["authorization"])
		}
		if set[ConsoleInstanceHeader] != "i1" {
			t.Fatalf("instance header = %q", set[ConsoleInstanceHeader])
		}
	})

	t.Run("no credential at all is only tagged", func(t *testing.T) {
		set := setHeaders(t, f.process(t, consoleRequest())[0])
		if len(set) != 1 || set[ConsoleInstanceHeader] != "i1" {
			t.Fatalf("set = %v", set)
		}
	})

	t.Run("a forged instance header is overwritten", func(t *testing.T) {
		set := setHeaders(t, f.process(t, consoleRequest(ConsoleInstanceHeader, "someone-else"))[0])
		if set[ConsoleInstanceHeader] != "i1" {
			t.Fatalf("instance header = %q", set[ConsoleInstanceHeader])
		}
	})
}

func TestConsoleRequestsAreTaggedEvenWithoutTheOptIn(t *testing.T) {
	// Substrate has already put the instance's credential in place; authz only tags the request, so console can
	// refuse a user's sign-in arriving from the box some other way (a websocket's params, a session)
	f := newAuthzFixture(t, consoleSignInInstance(false))
	set := setHeaders(t, f.process(t, consoleRequest("authorization", "Bearer user-session-jwt"))[0])
	if len(set) != 1 || set[ConsoleInstanceHeader] != "i1" {
		t.Fatalf("set = %v, want only the instance tag", set)
	}

	f = newAuthzFixture(t, consoleSignInInstance(true))
	out := f.process(t, requestHeaders(devboxWorker, "GET", "pypi.org", "/simple/"))
	if m := out[0].GetRequestHeaders().GetResponse().GetHeaderMutation(); m != nil {
		t.Fatalf("other hosts are untouched; got %v", m)
	}
}

func TestConsoleSignInPolicyLeavesTheConsoleHostToAuthz(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		p := BuildPolicy(InstanceInfo{InstanceID: "i", ConsoleHost: "console.example.com", ConsoleSignIn: enabled, Gateway: testGateway()})
		var console *Rule
		for i := range p.Rules {
			if p.Rules[i].Host == "console.example.com" {
				console = &p.Rules[i]
			}
		}
		if console == nil || console.Scheme != SchemeHTTPS {
			t.Fatalf("enabled=%v: want an inspected https console rule, got %+v", enabled, console)
		}
		if injects := console.InjectHeader != ""; injects == enabled {
			t.Fatalf("enabled=%v: injects=%v", enabled, injects)
		}
	}
}

func TestDevboxPlaceholderMatchesTheHarness(t *testing.T) {
	if devboxPlaceholder != harness.PlaceholderKey {
		t.Fatalf("devboxPlaceholder %q has drifted from harness.PlaceholderKey %q", devboxPlaceholder, harness.PlaceholderKey)
	}
}
