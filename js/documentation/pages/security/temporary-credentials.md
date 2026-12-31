---
title: Temporary credentials
description: Give people approved, time-limited access when they need it, instead of standing admin permissions
---

## Overview

Most of the time, nobody needs admin access to production. When they do, they usually need it for minutes. A `TemporaryCredential` defines access that someone can request, others approve, and that then expires on its own.

The aim is to have as few idle credentials as possible. Standing permissions stay low, and elevated access only exists while someone is using it.

## Walkthrough

Here's what it looks like to get admin access to a cluster for an hour. To create the credential used here, see [Set one up](#set-one-up).

### 1. Open temporary credentials

Open the cluster in the Kubernetes dashboard, and select **Temporary credentials** at the bottom of the sidebar. The button only appears if there's a credential you can request for that cluster.

![The Kubernetes dashboard, with the Temporary credentials button highlighted](/assets/security/temporary-credentials/open-from-cluster.png)

If you only need more permissions in Plural itself, go to **Temporary credentials** in your profile instead.

### 2. Request one

The panel lists the credentials you can request, with the group each one grants, how long it lasts and how many approvals it needs. Select **Request**, say why you need it, and submit.

![The temporary credentials panel, with a credential to request](/assets/security/temporary-credentials/request.png)

Your request then shows an approval link. Send it to an approver.

### 3. Get it approved

The link shows the approver who is asking, for which cluster, and why. They select **Approve** or **Deny**, and log in again to confirm it's them.

![An approver's view of a pending request](/assets/security/temporary-credentials/approve.png)

### 4. Activate it

Once it's approved, go back to the panel. To use the access in the Kubernetes dashboard, check **Use this credential in the dashboard for this cluster**. Then select **Activate** and log in again.

Plural shows the cluster token once, so copy it now if you want to use it with [`kubectl`](#use-it-with-kubectl).

While the credential is active, the header shows its cluster, its group and the time left. Select the **X** beside it to end it early.

![The dashboard with an active temporary credential in the header](/assets/security/temporary-credentials/active-in-dashboard.png)

### 5. Use it in a workbench (optional)

Workbench jobs don't use your elevated access unless you ask them to. To run a job with it, select the key icon below the prompt before you send it. If someone else follows up on the job, it stops running with your elevated access.

![A workbench prompt, with the key icon for running a job with a temporary credential](/assets/security/temporary-credentials/workbench.png)

## How it works

Each temporary credential has a group named `plrl:jit:<name>`. You grant permissions to that group with ordinary role bindings, but nobody can ever be a member of it, so the bindings do nothing by themselves. Activating an approved request is the only way to get the group.

{% mermaid %}
sequenceDiagram
    participant U as Requester
    participant P as Plural
    participant A as Approvers
    participant K as Cluster
    U->>P: Request a credential, with a reason
    P-->>U: Approval link
    U->>A: Share the link
    A->>P: Log in again and approve
    U->>P: Log in again and activate
    P-->>U: Console elevation and cluster token
    U->>K: kubectl with the jit group
    K->>K: RBAC check
    Note over U,K: Access ends when the duration runs out
{% /mermaid %}

An activated request can grant two things:

- **Console permissions.** The requester's login session gains the group, wherever you've bound it in Plural's own permissions.
- **Kubernetes permissions.** If the request names a cluster, the requester also gets a token that carries the group on that cluster only.

## Set one up

{% callout severity="info" %}
Approving always requires logging in again through your identity provider, and so does activating by default. Users therefore need to log in to Plural with [OIDC](/getting-started/advanced-config/sandboxing#bring-your-own-oidc). The provider must return the `auth_time` claim.
{% /callout %}

### 1. Create the TemporaryCredential

Create this on your management cluster:

```yaml
apiVersion: deployments.plural.sh/v1alpha1
kind: TemporaryCredential
metadata:
  name: prod-admin
  namespace: infra
spec:
  description: Break glass admin access to production clusters
  groupName: plrl:jit:prod-admin
  duration: 30m
  approvalsRequired: 1
  tags: # which clusters it can be used on
    env: prod
  requestBindings:
    - groupName: sre
  approveBindings:
    - groupName: sre-leads
```

| Field | What it does |
| --- | --- |
| `groupName` | The group a request grants. It must start with `plrl:jit:`. |
| `duration` | How long access lasts once activated. The maximum is 1 hour, unless you change `console.config.jitMaxDuration` in the console chart. |
| `approvalsRequired` | How many different people must approve, from 1 to 10. Defaults to 1. |
| `requestBindings` | Who can request it. |
| `approveBindings` | Who can approve it. |
| `projectRef`, `tags`, `clusterRefs` | Which clusters it can be used on. A cluster must match all of those you set. If you set none, it only grants console permissions. |
| `allowAdminSelfApproval` | Lets admins approve their own requests. Off by default. |
| `sudoRequired` | Whether the requester must log in again to activate a request. On by default. Turn it off to [use the credential from CI](#use-one-from-ci). |

### 2. Grant the group permissions in Kubernetes

Bind the group on the clusters the credential applies to:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: plrl-jit-prod-admin
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: cluster-admin
subjects:
  - apiGroup: rbac.authorization.k8s.io
    kind: Group
    name: plrl:jit:prod-admin
```

To roll this out across your fleet, sync it with a `GlobalService`, as in [Add RBAC to the K8s dashboard](/getting-started/how-to-use/rbac).

### 3. Grant the group permissions in Plural (optional)

To elevate what someone can do in Plural itself, use the group in a policy binding, like any other group. For example, this gives it write access to a project:

```yaml
apiVersion: deployments.plural.sh/v1alpha1
kind: Project
metadata:
  name: production
spec:
  name: production
  bindings:
    read:
      - groupName: sre
    write:
      - groupName: plrl:jit:prod-admin
```

## Use it with kubectl

Pass the token you copied to the Plural CLI. This adds a separate context and leaves your usual one alone:

```sh
pbpaste | plural cd clusters kubeconfig @prod --temp -
```

On Linux, use `wl-paste` or `xclip -o -selection clipboard` instead of `pbpaste`.

## Use one from CI

Some pipelines occasionally need more access than you'd want them to always have, like running a production migration. With a temporary credential, the job asks for that access, waits for someone to approve it, and gets a cluster token that expires by itself.

A job can't log in again as a person would, so set `sudoRequired: false`, and let the job's service account request it:

```yaml
apiVersion: deployments.plural.sh/v1alpha1
kind: TemporaryCredential
metadata:
  name: ci-migrations
  namespace: infra
spec:
  description: Run database migrations in production
  groupName: plrl:jit:ci-migrations
  duration: 15m
  sudoRequired: false
  tags:
    env: prod
  requestBindings:
    - userEmail: ci-bot@example.com
  approveBindings:
    - groupName: sre-leads
```

The service account also needs read access to the cluster. Authenticate the job with a [federated credential](/security/federated-credentials) that has the `temporary_credential.write` and `cluster.read` scopes, so there's no Plural token to store.

{% callout severity="warning" %}
Without `sudoRequired`, anyone holding the requester's Plural token or session can activate a request once it's approved. Use a separate credential for CI, grant its group only what the job needs, and keep `duration` short.
{% /callout %}

### Go client

The [Go client](https://github.com/pluralsh/plural/tree/master/go/client) requests a credential by name, waits for the approval and returns the token:

```go
console, err := client.NewFederatedClient(consoleURL, "ci-bot@example.com", subjectToken)
if err != nil {
	return err
}

token, err := client.RequestTemporaryCredential(ctx, console, "ci-migrations", "prod",
	client.WithReason("Run the 2.4 migration"),
	client.WithPollInterval(time.Minute),
	client.WithOnRequest(func(request *client.TemporaryCredentialRequestFragment) {
		fmt.Println("Approve at", client.TemporaryCredentialApprovalURL(consoleURL, request))
	}),
)
```

- `subjectToken` is a function that returns your CI provider's OIDC token. It's called again whenever the client renews its Plural token, so return a fresh one each time.
- `"prod"` is the cluster's handle.
- `WithPollInterval` sets how often the client checks for the approval. It defaults to 2 minutes.
- `WithOnRequest` gives you the request as soon as it's made, so you can send approvers the link.

The call blocks until someone responds, or until the request lapses after 24 hours. Give `ctx` a deadline to stop sooner, and the client then cancels the request. The token only works through Plural's Kubernetes proxy, so pass it to the Plural CLI as in [Use it with kubectl](#use-it-with-kubectl).

## What is enforced

- **Nobody approves their own request**, except admins where `allowAdminSelfApproval` is on. Admins can request and approve any credential.
- **Only people can approve**, and they must log in again to do it. Service accounts can never approve a request, and can only request credentials with `sudoRequired: false`.
- **Console permissions are only for login sessions.** Access tokens never carry them, so a service account can only get a cluster token.
- **Requests go stale.** A request lapses if it isn't approved within 24 hours, and an approval lapses if it isn't activated within 1 hour.
- **Approvals apply to what was reviewed.** Changing a credential cancels its open requests.
- **Requesters need read access to the cluster already.** A temporary credential raises access to a cluster someone can see. It doesn't reveal new ones.
- **A cluster token works on one cluster**, and only through Plural's Kubernetes proxy.

{% callout severity="warning" %}
Ending a credential early stops its console permissions, but a cluster token that was already issued works until it expires. Keep `duration` short. In an emergency, delete the group's role bindings on the cluster to cut it off immediately.
{% /callout %}

If you've configured a SIEM export, Plural sends it an event whenever a credential is requested, approved, denied, activated or cancelled. The Kubernetes audit log on each cluster shows the user and the group they acted with.

## Designing for least privilege

Temporary credentials work best as the top layer of an access model where everything beneath them is narrow:

| Layer | Who has it | What to grant |
| --- | --- | --- |
| Standing access | Everyone, through groups synced from your identity provider | Read access to the projects they work on, and view-only Kubernetes RBAC |
| Routine changes | Git, through reviewed pull requests | Deployments through GitOps, so people don't need direct write access |
| Automation | One dedicated user per use case | [Federated credentials](/security/federated-credentials) with narrow scopes |
| Escalation | Eligible people, after approval | Temporary credentials |

To move to this model:

1. **Find your standing admin access.** Look for groups bound to `cluster-admin`, groups with write access to a whole project, and long-lived access tokens.
2. **Replace it with read access,** and create a temporary credential for each kind of elevated work.
3. **Match approvals to the risk.** For example, one approver to restart workloads for 30 minutes, and two for `cluster-admin`.
4. **Prefer several small credentials to one large one.** A `plrl:jit:prod-debug` group that can only read logs and exec into pods will cover many requests that would otherwise need admin.
5. **Keep the Plural admin role to a few people.** Admins can approve any request, so they're part of your approval chain.

Make sure enough approvers are available outside office hours, so that nobody is tempted to keep standing access for emergencies.

## Reference

See [TemporaryCredential](/api-reference/kubernetes/management-api-reference#temporarycredential) in the API reference for every field.
