---
title: Temporary credentials
description: Give people approved, time-limited access when they need it, instead of standing admin permissions
---

## Overview

Most of the time, nobody needs admin access to production. When they do, they usually need it for minutes. A `TemporaryCredential` defines access that someone can request, others approve, and that then expires on its own.

The aim is to have as few idle credentials as possible. Standing permissions stay low, and elevated access only exists while someone is using it.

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
Approving and activating both require logging in again through your identity provider, so users need to log in to Plural with [OIDC](/getting-started/advanced-config/sandboxing#bring-your-own-oidc). The provider must return the `auth_time` claim.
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

## Use one

1. **Request it.** For access to a cluster, open the cluster in the Kubernetes dashboard and select **Temporary credentials**. For console permissions only, use **Temporary credentials** in your profile. Give a reason, so approvers know what they're agreeing to.
2. **Share the approval link** with your approvers.
3. **Activate it** once it's approved. If the request names a cluster, copy the token, which is only shown once.

To use the token with `kubectl`, pass it to the Plural CLI. This adds a separate context and leaves your usual one alone:

```sh
pbpaste | plural cd clusters kubeconfig @prod --temp -
```

On Linux, use `wl-paste` or `xclip -o -selection clipboard` instead of `pbpaste`.

## What is enforced

- **Nobody approves their own request**, except admins where `allowAdminSelfApproval` is on. Admins can request and approve any credential.
- **Only people can take part.** Service accounts can't request or approve, and access tokens never carry an elevation.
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
