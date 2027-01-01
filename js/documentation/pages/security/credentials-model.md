---
title: Credentials model
description: How the management cluster, workload clusters and the workloads on them authenticate to Plural with ephemeral credentials
---

## Overview

Plural is designed to work with ephemeral credentials end to end. Each component starts from an identity its platform already gives it, usually a Kubernetes service account token, and exchanges it for a short-lived Plural token. Tokens are renewed automatically, so there's nothing to rotate by hand, and a leaked one soon stops working.

| Who | Proves its identity with | Receives | Lifetime |
| --- | --- | --- | --- |
| Management cluster controller | Its projected service account token | A token for the Plural user it acts as | 1 hour |
| Deployment operator, on every cluster | Its projected service account token | A token for its own cluster | 15 minutes |
| Stack, sentinel and agent runs | The run pod's projected service account token | A token limited to that run | 15 minutes, and only while the run is live |
| Devboxes | The sandbox's identity, checked by the egress gateway | [Credentials for that instance](/security/devbox-credentials), mostly kept outside the box | 1 hour or less for tokens Plural issues |
| CI and your own automation | Any OIDC token | A token limited to the scopes you choose | 1 hour |
| People who need more access | A login and an approval | [Temporary elevation](/security/temporary-credentials) | At most 1 hour by default |

Kubernetes issues and rotates projected service account tokens itself. Each is minted for a specific audience, so a token meant for one exchange can't be used in another.

## The management cluster

The controller on your management cluster reconciles Plural's custom resources, such as `ServiceDeployment` and `InfrastructureStack`, through the Plural API. It authenticates with a built-in federated credential that Plural creates and manages for you.

{% mermaid %}
sequenceDiagram
    participant K as API server
    participant C as Controller
    participant P as Plural
    K->>C: Service account token
    C->>P: Exchange the token
    P->>K: Read the public signing keys, if not cached
    P->>P: Verify the token
    P-->>C: Plural token, valid for 1 hour
    C->>P: Reconcile resources
    Note over C,P: Renewed at 80% of its lifetime
{% /mermaid %}

The controller's token is minted for the `plural-console` audience, and the built-in credential is pinned to exactly one service account, the controller's. Plural reads the signing keys and issuer from the management cluster's own API server, never from the token or the caller. When Kubernetes rotates its keys, Plural picks up the new ones.

If the control plane runs somewhere else, as with [Plural Cloud](/getting-started/first-steps/plural-cloud), it reads those keys through the management cluster's agent tunnel instead.

This is on by default in the console chart. `controller.impersonateUser` sets the user the controller acts as.

### Limiting the controller by namespace

By default the controller has the permissions of the user it acts as. In a multi-tenant setup, use `NamespaceCredentials` to reconcile a team's namespaces as a less privileged user. Its `federation` field does this without a stored token:

```yaml
apiVersion: deployments.plural.sh/v1alpha1
kind: NamespaceCredentials
metadata:
  name: payments
spec:
  namespaces:
    - payments
  federation:
    user: payments-bot@example.com
    kubernetes: # the service account the controller itself runs as
      cluster: mgmt # the handle of your management cluster
      namespace: plrl-console
      serviceAccount: console-operator-controller-manager
```

See [Projects and multi-tenancy](/plural-features/projects-and-multi-tenancy) for the full pattern.

## Workload clusters

Plural can't call into your workload clusters, so it can't fetch their signing keys. Instead, the deployment operator on each cluster registers them. From then on, the operator and every workload it starts authenticate with their own service account tokens.

{% mermaid %}
sequenceDiagram
    participant K as API server
    participant O as Operator
    participant R as Run pod
    participant P as Plural
    O->>K: Read the public signing keys
    O->>P: Register keys with deploy token
    P-->>O: Lease for this cluster
    loop Before each token expires
    O->>P: Exchange its service account token
    P-->>O: Cluster token, valid for 15 minutes
    end
    O->>R: Start a stack, sentinel or agent run
    R->>P: Exchange pod's token
    P->>P: Verify pod and live run
    P-->>R: Run token, valid for 15 minutes
{% /mermaid %}

When a run exchanges its token, Plural checks that it comes from the right cluster, service account and pod, and that the run is still live.

### What the deploy token is for

A cluster is installed with a deploy token, which it needs to introduce itself. It registers the cluster's keys the first time, and again if the operator has been gone for longer than its 24-hour lease.

Once a cluster has used federation for 24 hours, and while its lease is live, Plural narrows the deploy token. It can then only open the agent tunnel and recover the registration, so it's no longer a way into the cluster's API. An operator that doesn't support federation keeps using its deploy token in full, so upgrade older operators to benefit from this.

### Changing the registered keys

Once a cluster is registered, replacing its keys takes two proofs: a signature from the operator's own private key, and a service account token that verifies against the keys Plural already trusts. Reading the operator's secret alone isn't enough to take over a cluster. The operator replaces its private key every 30 days.

### What a run can do

A run never asks for permissions. Plural decides them from the kind of run:

| Run | Can access |
| --- | --- |
| Stack run | That run, and its stack's state |
| Sentinel run | That sentinel job |
| Agent run | That agent run, plus the AI proxy and workbench tools for it |

The token stops working once the run finishes, even if it hasn't expired.

## Credentials for your cloud

Plural doesn't need your cloud keys either. Terraform and other cloud operations run on your own clusters, so give those pods an identity from your cloud: IAM roles for service accounts or Pod Identity on EKS, Workload Identity on GKE, or Workload Identity on AKS. See [Customize stack runners](/plural-features/stacks-iac-management/customize-runners).

Devboxes can get cloud access without a stored key too. Plural acts as their OIDC identity provider, and your cloud trusts it directly. See [Cloud access with OIDC federation](/security/devbox-credentials#cloud-access-with-oidc-federation).

## What is still long-lived

A few secrets remain. Know where they are, so you can protect or avoid them:

| Secret | How to reduce the risk |
| --- | --- |
| Cluster deploy tokens | Narrowed automatically once a cluster federates |
| Personal and service account access tokens | Use [federated credentials](/security/federated-credentials) for automation, and delete tokens you no longer need. [Creating one from the console](#creating-access-tokens) takes a fresh login |
| Source control credentials | Use a GitHub App where you can, rather than a personal access token |
| Plural's own secrets, such as its encryption key, database URL and OIDC client secret | Load them from your cloud's secret manager with `secretStore` in the console chart |

### Creating access tokens

An access token outlives the browser session that creates it, so the console asks you to log in again first. This keeps a malicious script or browser extension from quietly turning your session into a lasting token. It covers your own tokens, those of service accounts, creating or changing [federated credentials](/security/federated-credentials), and making someone an admin or letting them assume a service account.

- **Automation isn't affected.** A caller that already uses an access token or a federated credential can still create them, as can `ServiceAccount` and `FederatedCredential` resources.
- **Stop impersonating first.** A service account can't log in again, so you can't create a token while impersonating one.
- **It needs OIDC.** A console where people log in with a password doesn't ask.

Your identity provider has to support `prompt=login` and return `auth_time` in its ID tokens. If yours can't, set `CONSOLE_DISABLE_ACCESS_TOKEN_SUDO` to `"true"` with `extraEnv` in the console chart.

## Scripts in the browser

The console only runs scripts it serves itself, enforced with a content security policy. If a proxy or CDN in front of your console adds its own scripts to the page, they're blocked. To allow them, set `CONSOLE_CSP_REPORT_ONLY` to `"true"` with `extraEnv` in the console chart, which reports violations in the browser's console instead of blocking them.
