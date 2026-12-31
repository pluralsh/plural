---
title: Federated credentials
description: Authenticate CI, Kubernetes workloads and your own tools to Plural with OIDC instead of stored tokens
---

## Overview

A `FederatedCredential` lets an external identity act as a Plural user. If a platform can issue OIDC tokens, as GitHub Actions, GitLab and Kubernetes can, its workloads can call the Plural API without a stored secret.

{% mermaid %}
sequenceDiagram
    participant W as Your workload
    participant I as Identity provider
    participant P as Plural
    W->>I: Request an OIDC token
    I-->>W: Signed token
    W->>P: Exchange token for a user
    P->>I: Fetch the issuer's public keys
    P->>P: Match a credential
    P-->>W: Scoped token, valid for 1 hour
    W->>P: Call the API
{% /mermaid %}

## Define a credential

Create a dedicated user for each kind of automation, then a credential that points at it:

```yaml
apiVersion: deployments.plural.sh/v1alpha1
kind: ServiceAccount
metadata:
  name: ci-bot
spec:
  email: ci-bot@example.com
---
apiVersion: deployments.plural.sh/v1alpha1
kind: FederatedCredential
metadata:
  name: gh-actions
spec:
  issuer: https://token.actions.githubusercontent.com
  aud: https://github.com/my-org
  user: ci-bot@example.com
  scopes:
    - catalog.write
  claimsLike:
    sub: "repo:my-org/my-repo:ref:refs/heads/main"
```

| Field | What it does |
| --- | --- |
| `issuer` | The URL of the identity provider. It must match the token's `iss` claim, and Plural must be able to reach its discovery document. |
| `user` | The email of the Plural user the token acts as. |
| `claimsLike` | A regex for each claim that must match. Every one must match the entire value, so use `.*` where you want a wildcard. |
| `aud` | The audience the token must have been issued for. If unset, any audience is accepted. |
| `scopes` | What the token may do, out of what the user can already do. Required when you set `issuer`. |

{% callout severity="danger" %}
Always set `claimsLike`. Without it, the credential accepts **every** token from the issuer. For a shared issuer like GitHub's, that means any repository on GitHub.
{% /callout %}

### Keep credentials narrow

- **Set `aud`.** Otherwise, a token issued for another service could be replayed against Plural.
- **Match a specific `sub`.** Pin the repository and the branch or environment. `repo:my-org/.*` lets anyone who can push a workflow anywhere in your organization use the credential.
- **Limit both the user and the scopes.** A token can never do more than its user, so grant that user only the RBAC it needs. Don't use `console@plural.sh`, which is a privileged internal user whose actions are left out of audit logs.

Scopes are named `<resource>.<action>`, like `catalog.write` or `service.read`, and a resource's `write` scope includes reading it. The [REST API reference](/api-reference/rest) lists what each endpoint needs. If a token matches several of a user's credentials, it gets the scopes of all of them.

## GitHub Actions

With the credential above in place, the `setup-plural` action does the exchange for you:

```yaml
name: Deploy

on:
  push:
    branches: [main]

jobs:
  deploy:
    runs-on: ubuntu-latest
    permissions:
      id-token: write # lets the job request an OIDC token
      contents: read
    steps:
      - name: Authenticate to Plural
        id: plural
        uses: pluralsh/setup-plural@v2
        with:
          consoleUrl: https://console.example.com
          email: ci-bot@example.com # the user on the federated credential
      - name: Trigger a PR automation
        uses: pluralsh/trigger-pull-request@v2
        with:
          url: https://console.example.com
          token: ${{ steps.plural.outputs.consoleToken }}
          prAutomation: my-automation
          branch: plural/update-${{ github.sha }}
          context: |
            {"tag": "${{ github.sha }}"}
```

The action also sets `PLURAL_CONSOLE_URL` and `PLURAL_CONSOLE_TOKEN`, so later steps can use the `plural` CLI directly. It requests GitHub's default audience, `https://github.com/<owner>`, which is why the credential above uses that for `aud`.

If the exchange is refused, compare your `claimsLike` with the token's subject, which the action prints in its log. GitHub changes the format of `sub` for pull requests and environments, and organizations can customize it.

See [Integration with GitHub Actions](/plural-features/continuous-deployment/github-actions-ci) for a full image build and deploy pipeline.

## The token exchange API

Anything that can get an OIDC token can do the same with one request. It needs no other authentication:

```sh
curl -sS -X POST https://console.example.com/v1/token/exchange \
  -H "Content-Type: application/json" \
  -d "{\"email\": \"ci-bot@example.com\", \"jwt\": \"$OIDC_TOKEN\"}"
```

| Body field | Value |
| --- | --- |
| `email` | The user to act as, which must be the `user` of a matching credential |
| `jwt` | The OIDC token, which must have `iss` and `aud` claims |

A successful exchange returns `200` with a token that's valid for one hour:

```json
{ "access_token": "eyJhbGciOi..." }
```

Send it as `Authorization: Bearer <token>` to the GraphQL or REST API. There's no refresh token. To renew, exchange a fresh OIDC token.

A refused exchange returns `403` with an `error` message:

| Error | What to check |
| --- | --- |
| `no federated credentials for <email> match jwt claims` | The email, issuer, `aud` and `claimsLike`. Unknown users get this same error, so that it can't be used to discover accounts. |
| `invalid jwt format, must include iss and aud claims` | That you sent the OIDC token itself, and that it has an audience. |
| `invalid issuer url from jwt` | That Plural can reach the issuer's discovery document. |
| `could not validate jwt` | That the token hasn't expired, and was signed by the issuer. |

{% callout severity="info" %}
The exchange is served on your main Plural host, not on the agent host of a [split-horizon setup](/plural-features/security/network-security#split-horizon). Workloads using it need to be able to reach the main host.
{% /callout %}

### Example: GitLab CI

```yaml
apiVersion: deployments.plural.sh/v1alpha1
kind: FederatedCredential
metadata:
  name: gitlab-ci
spec:
  issuer: https://gitlab.com
  aud: https://console.example.com
  user: ci-bot@example.com
  scopes:
    - catalog.write
  claimsLike:
    sub: "project_path:my-group/my-project:ref_type:branch:ref:main"
```

```yaml
deploy:
  image: alpine:3
  id_tokens:
    OIDC_TOKEN:
      aud: https://console.example.com
  before_script:
    - apk add --no-cache curl jq
  script:
    - |
      export PLURAL_CONSOLE_URL=https://console.example.com
      export PLURAL_CONSOLE_TOKEN=$(jq -n --arg jwt "$OIDC_TOKEN" '{email: "ci-bot@example.com", jwt: $jwt}' \
        | curl -sSf -X POST "$PLURAL_CONSOLE_URL/v1/token/exchange" -H "Content-Type: application/json" -d @- \
        | jq -r .access_token)
```

### Example: a Kubernetes workload

For a pod on a cluster that Plural manages, use `kubernetes` instead of `issuer`. Plural reads the cluster's keys through its agent tunnel, so this works even if the cluster's issuer isn't public:

```yaml
apiVersion: deployments.plural.sh/v1alpha1
kind: FederatedCredential
metadata:
  name: release-bot
spec:
  user: release-bot@example.com
  aud: plural
  scopes:
    - service.write
  kubernetes:
    cluster: prod # the cluster's handle in Plural
    namespace: releases
    serviceAccount: release-bot
```

The credential only accepts that service account, so `claimsLike` isn't needed. If you leave out `scopes` here, the token gets all of the user's permissions.

Then mount a projected token with the same audience in the pod:

```yaml
spec:
  serviceAccountName: release-bot
  containers:
    - name: release-bot
      image: ghcr.io/my-org/release-bot:latest
      volumeMounts:
        - name: plural-token
          mountPath: /var/run/secrets/plural
          readOnly: true
  volumes:
    - name: plural-token
      projected:
        sources:
          - serviceAccountToken:
              audience: plural
              expirationSeconds: 3600 # at most 2 hours
              path: token
```

## Go client

The [Go client](https://github.com/pluralsh/plural/tree/master/go/client) can do the exchange and renew the token for you:

```go
package main

import (
	"context"
	"log"

	"github.com/pluralsh/plural/go/client"
)

func main() {
	console, err := client.NewFederatedClient(
		"https://console.example.com",
		"release-bot@example.com",
		client.SubjectTokenFile("/var/run/secrets/plural/token"),
	)
	if err != nil {
		log.Fatal(err)
	}

	svc, err := console.GetServiceDeploymentByHandle(context.Background(), "prod", "my-service")
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("found service %s", svc.ServiceDeployment.ID)
}
```

The token is exchanged on first use, and renewed in the background at 80% of its lifetime. `SubjectTokenFile` reads the file again for each exchange, so it follows Kubernetes' own token rotation.

For any other source, pass your own function. It's called for every exchange, so return a fresh token each time:

```go
subject := func(ctx context.Context) (string, error) {
	return myProvider.IDToken(ctx, "https://console.example.com")
}
```

For the REST API, or to get the token itself, use the token source directly:

```go
source, err := client.NewFederatedTokenSource("https://console.example.com", "release-bot@example.com", subject)

token, err := source.Token(ctx) // the current token, renewed if needed
httpClient := source.HTTPClient() // adds the token to requests to Plural, and to no other host
```

To trust a private CA, pass your own `http.Client` with `client.WithFederationHTTPClient`. The console URL must use HTTPS, unless it's a loopback address. If you have to use plain HTTP, such as inside the cluster, `client.WithInsecureHTTP()` allows it.

## Terraform

The Plural Terraform provider supports the exchange too:

```tf
provider "plural" {
  console_url = "https://console.example.com"

  oidc = {
    token_file  = "/var/run/secrets/plural/token"
    actor_email = "release-bot@example.com"
  }
}
```

## Reference

See [FederatedCredential](/api-reference/kubernetes/management-api-reference#federatedcredential) in the API reference for every field.
