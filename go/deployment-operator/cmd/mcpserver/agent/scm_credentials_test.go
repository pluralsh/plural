package main

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/samber/lo"

	consoleclient "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/deployment-operator/pkg/agentrun-harness/environment"
)

type agentRunFetcherStub struct {
	agentRun *consoleclient.AgentRunCredentialsFragment
	err      error
}

func (s agentRunFetcherStub) GetAgentRunCredentials(context.Context, string) (*consoleclient.AgentRunCredentialsFragment, error) {
	return s.agentRun, s.err
}

func TestRefreshCredentials(t *testing.T) {
	t.Setenv(environment.EnvGitAccessToken, "old-token")
	t.Setenv("HTTP_PROXY", "http://container-proxy.example.com:8080")
	t.Setenv("HTTPS_PROXY", "http://container-proxy.example.com:8080")
	pluralToken := "new-plural-token"
	noProxy := "github.internal"
	client := agentRunFetcherStub{
		agentRun: &consoleclient.AgentRunCredentialsFragment{
			ScmCreds: &consoleclient.ScmCredentialFragment{
				Token: "new-token",
				Proxy: &consoleclient.ScmCredentialFragment_Proxy{
					Enabled: true,
					URL:     "http://proxy.example.com:8080",
					Noproxy: &noProxy,
				},
			},
			PluralCreds: &consoleclient.PluralCredsFragment{Token: &pluralToken},
		},
	}
	credentials := newCredentialStore("old-plural-token")

	if err := refreshCredentials(context.Background(), client, "run-id", credentials); err != nil {
		t.Fatalf("refreshCredentials() error = %v", err)
	}
	if token := os.Getenv(environment.EnvGitAccessToken); token != "new-token" {
		t.Fatalf("GIT_ACCESS_TOKEN = %q, want %q", token, "new-token")
	}
	if token := credentials.PluralToken(); token != pluralToken {
		t.Fatalf("PluralToken() = %q, want %q", token, pluralToken)
	}
	if proxy := os.Getenv("HTTP_PROXY"); proxy != "http://container-proxy.example.com:8080" {
		t.Fatalf("HTTP_PROXY = %q, want process environment unchanged", proxy)
	}
	if proxy := os.Getenv("HTTPS_PROXY"); proxy != "http://container-proxy.example.com:8080" {
		t.Fatalf("HTTPS_PROXY = %q, want process environment unchanged", proxy)
	}
	scmCredential, _ := credentials.scmCredential.Load().(scmCredential)
	if scmCredential.proxyURL != "http://proxy.example.com:8080" {
		t.Fatalf("proxy URL = %q, want configured proxy", scmCredential.proxyURL)
	}
	if scmCredential.noProxy != "github.internal" {
		t.Fatalf("no proxy = %q, want %q", scmCredential.noProxy, "github.internal")
	}
}

func TestRefreshCredentialsRequiresSCMCreds(t *testing.T) {
	pluralToken := "new-plural-token"
	credentials := newCredentialStore("old-plural-token")
	err := refreshCredentials(context.Background(), agentRunFetcherStub{
		agentRun: &consoleclient.AgentRunCredentialsFragment{
			PluralCreds: &consoleclient.PluralCredsFragment{Token: &pluralToken},
		},
	}, "run-id", credentials)

	if err == nil {
		t.Fatal("refreshCredentials() error = nil, want missing SCM creds error")
	}
	if token := credentials.PluralToken(); token != pluralToken {
		t.Fatalf("PluralToken() = %q, want %q despite missing SCM creds", token, pluralToken)
	}
}

func TestRefreshCredentialsRequiresPluralCreds(t *testing.T) {
	t.Setenv(environment.EnvGitAccessToken, "old-token")
	err := refreshCredentials(context.Background(), agentRunFetcherStub{
		agentRun: &consoleclient.AgentRunCredentialsFragment{
			ScmCreds: &consoleclient.ScmCredentialFragment{Token: "new-token"},
		},
	}, "run-id", newCredentialStore("old-token"))

	if err == nil {
		t.Fatal("refreshCredentials() error = nil, want missing Plural creds error")
	}
	if token := os.Getenv(environment.EnvGitAccessToken); token != "new-token" {
		t.Fatalf("GIT_ACCESS_TOKEN = %q, want %q despite missing Plural creds", token, "new-token")
	}
}

func TestNextRefreshFollowsTokenExpiry(t *testing.T) {
	now := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *string {
		s := now.Add(d).Format(time.RFC3339)
		return &s
	}
	cases := []struct {
		name      string
		expiresAt *string
		want      time.Duration
	}{
		{name: "static token", want: scmCredentialsRefreshInterval},
		{name: "fresh app token", expiresAt: at(time.Hour), want: scmCredentialsRefreshInterval},
		{name: "half-used app token", expiresAt: at(30 * time.Minute), want: 20 * time.Minute},
		{name: "nearly expired app token", expiresAt: at(5 * time.Minute), want: scmCredentialsRetryInterval},
		{name: "garbage expiry", expiresAt: lo.ToPtr("soon"), want: scmCredentialsRefreshInterval},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			credentials := newCredentialStore("plural-token")
			if err := credentials.updateSCMCredentials(&consoleclient.AgentRunCredentialsFragment{
				ScmCreds: &consoleclient.ScmCredentialFragment{Token: "token", ExpiresAt: tc.expiresAt},
			}); err != nil {
				t.Fatalf("updateSCMCredentials() error = %v", err)
			}
			if got := credentials.nextRefresh(now, scmCredentialsRefreshInterval); got != tc.want {
				t.Fatalf("nextRefresh() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestRefreshCredentialsReturnsFetchError(t *testing.T) {
	want := errors.New("request failed")
	err := refreshCredentials(
		context.Background(),
		agentRunFetcherStub{err: want},
		"run-id",
		newCredentialStore("old-token"),
	)

	if !errors.Is(err, want) {
		t.Fatalf("refreshCredentials() error = %v, want wrapped %v", err, want)
	}
}
