---
title: Devbox credentials
description: How devboxes use Git, Plural and your cloud without holding long-lived secrets, including cloud OIDC federation
---

## Overview

A [devbox](/plural-features/workbenches/devboxes) runs coding agents, the code they write and the packages they install. Any of those could read a secret stored in the box, so Plural keeps credentials out of it where it can:

- **Git, Plural and most model credentials never enter the box.** The egress gateway adds them to requests on the way out.
- **Cloud access uses OIDC federation.** The box gets a short-lived token, which your cloud exchanges for its own temporary credentials. Neither Plural nor the box stores a cloud key.

| Credential | In the box? | Lifetime |
| --- | --- | --- |
| Git and source control API | No | Up to 1 hour with a GitHub App. Other connections use the token you configured |
| Plural API, for the AI proxy, workbench tools and files | No | 1 hour, and only while the instance is live |
| Claude subscription or Gemini API key | No | Set by the provider |
| Codex subscription | Yes, in memory only | Refreshed automatically |
| Antigravity Google sign-in | Yes, made inside the box | Set by the provider |
| Cloud identity token | Yes | 10 minutes by default, 1 hour at most |
| Secrets you set in `spec.env` | Yes | Until you change them |

## Credentials added by the gateway

All traffic from a devbox goes through its egress gateway. Inside the box, tools only have a placeholder. The gateway works out which instance is calling, and adds the real credential only if that instance is allowed to use it on that host.

{% mermaid %}
sequenceDiagram
    participant B as Devbox
    participant G as Egress gateway
    participant P as Plural
    participant S as Git provider
    B->>G: git push, no credential
    G->>G: Check instance and repository
    G->>P: Get this instance's credential
    P-->>G: Short-lived credential
    G->>S: git push, with credential
    S-->>B: Result
{% /mermaid %}

The gateway caches credentials and renews them before they expire. An instance can't request another instance's credentials.

### Git access

Git credentials come from the runner's [SCM connections](/plural-features/workbenches/devboxes/repositories), or your default connection if it doesn't name any. The gateway checks each request against the repositories the instance may use, so a connection with wide access doesn't give the box the same reach. It also refuses pull requests opened directly through the provider's API, so that Plural can track them.

To keep this narrow:

- **Set `allowedRepositories`.** If it's empty, instances can use any repository the connection can reach.
- **Connect with a GitHub App,** so the gateway uses tokens that expire within an hour.

### Access to Plural

The instance's Plural token only reaches the AI proxy, its own workbench's tools and its own workbench's files. Tool calls run as the instance's owner, within the workbench's [policies](/plural-features/policy-management/workbench-policies).

Logging in to Plural from inside the box doesn't work by default, and few devboxes need it. If one does, for example to develop against Plural itself, set `consoleSignIn` on its `DevboxRunner`:

```yaml
spec:
  consoleSignIn: true
```

{% callout severity="warning" %}
This applies to every instance of the runner. Each instance's owner can then log in from inside it, and agents in the box can use that login to do anything its owner can do in Plural.
{% /callout %}

Only the owner's own login works from an instance. Turning the setting off also applies to running instances, and closes any live connections those logins opened.

## Cloud access with OIDC federation

Plural is an OIDC identity provider for your devboxes. Each `DevboxRunner` has its own issuer and signing keys. You configure a cloud role to trust that issuer, and instances exchange their token for temporary credentials to the role.

{% mermaid %}
sequenceDiagram
    participant P as Plural
    participant B as Devbox
    participant C as Cloud STS
    participant A as Cloud API
    P->>B: OIDC token for this instance
    B->>C: Exchange the token
    C->>P: Fetch the issuer's public keys
    C->>C: Check issuer, subject and audience
    C-->>B: Temporary cloud credentials
    B->>A: Call the API
{% /mermaid %}

Plural replaces the token before it expires, and the AWS, Google Cloud and Azure SDKs handle the exchange. So do the `aws` and `gcloud` CLIs. The `az` CLI in the `devbox-fat` image logs in with the token for you. In other images, run `az login --service-principal --federated-token` with the token in `$AZURE_FEDERATED_TOKEN_FILE`.

### Set it up

1. In Plural, go to **Settings → AI → Devboxes**, open the runner's devbox and find **Cloud identity**. Copy its issuer URL and subject. The same page has these snippets with your values filled in.
2. Trust the issuer from your cloud, and give the role only the permissions agents need.
3. Add the identity to the runner's `spec.cloudIdentities`.

These examples are for a runner named `platform`:

{% tabs %}

{% tab title="AWS" %}

Create an IAM OIDC provider for the issuer, and a role that trusts it:

```hcl
locals {
  issuer = "https://console.example.com/oidc/devboxes/<devbox-id>"
}

resource "aws_iam_openid_connect_provider" "devbox" {
  url            = local.issuer
  client_id_list = ["sts.amazonaws.com"]
}

data "aws_iam_policy_document" "devbox_trust" {
  statement {
    actions = ["sts:AssumeRoleWithWebIdentity", "sts:TagSession"]
    principals {
      type        = "Federated"
      identifiers = [aws_iam_openid_connect_provider.devbox.arn]
    }
    condition {
      test     = "StringEquals"
      variable = "${trimprefix(local.issuer, "https://")}:aud"
      values   = ["sts.amazonaws.com"]
    }
    condition {
      test     = "StringEquals"
      variable = "${trimprefix(local.issuer, "https://")}:sub"
      values   = ["devbox:platform"]
    }
  }
}

resource "aws_iam_role" "devbox" {
  name               = "devbox-platform"
  assume_role_policy = data.aws_iam_policy_document.devbox_trust.json
}

resource "aws_iam_role_policy_attachment" "devbox" {
  role       = aws_iam_role.devbox.name
  policy_arn = "arn:aws:iam::aws:policy/ReadOnlyAccess" # narrow this to what agents need
}
```

`sts:TagSession` is required, because the token carries session tags. Then add the role to the runner:

```yaml
spec:
  cloudIdentities:
    - name: aws-dev
      default: true
      aws:
        roleArn: arn:aws:iam::123456789012:role/devbox-platform
```

{% /tab %}

{% tab title="Google Cloud" %}

Create a workload identity pool and provider for the issuer, and a service account that instances can impersonate:

```hcl
locals {
  issuer  = "https://console.example.com/oidc/devboxes/<devbox-id>"
  project = "acme-dev"
}

resource "google_iam_workload_identity_pool" "devboxes" {
  project                   = local.project
  workload_identity_pool_id = "plural-devboxes"
}

resource "google_iam_workload_identity_pool_provider" "devbox" {
  project                            = local.project
  workload_identity_pool_id          = google_iam_workload_identity_pool.devboxes.workload_identity_pool_id
  workload_identity_pool_provider_id = "devbox-platform"

  attribute_mapping = {
    "google.subject"      = "assertion.sub"
    "attribute.workbench" = "assertion.workbench"
    "attribute.user"      = "assertion.user"
  }
  attribute_condition = "assertion.sub == 'devbox:platform'"

  oidc {
    issuer_uri = local.issuer
  }
}

resource "google_service_account" "devbox" {
  project    = local.project
  account_id = "devbox-platform"
}

resource "google_service_account_iam_member" "devbox" {
  service_account_id = google_service_account.devbox.name
  role               = "roles/iam.workloadIdentityUser"
  member             = "principal://iam.googleapis.com/${google_iam_workload_identity_pool.devboxes.name}/subject/devbox:platform"
}

resource "google_project_iam_member" "devbox" {
  project = local.project
  role    = "roles/viewer" # narrow this to what agents need
  member  = google_service_account.devbox.member
}

output "workload_identity_provider" {
  value = google_iam_workload_identity_pool_provider.devbox.name
}
```

Then add the provider and service account to the runner. The provider's name uses your project number, not its ID:

```yaml
spec:
  cloudIdentities:
    - name: gcp-dev
      default: true
      gcp:
        workloadIdentityProvider: projects/123456789/locations/global/workloadIdentityPools/plural-devboxes/providers/devbox-platform
        serviceAccount: devbox-platform@acme-dev.iam.gserviceaccount.com
```

{% /tab %}

{% tab title="Azure" %}

Create an app registration that trusts the issuer, and give its service principal a role:

```hcl
locals {
  issuer = "https://console.example.com/oidc/devboxes/<devbox-id>"
}

data "azurerm_subscription" "current" {}

resource "azuread_application" "devbox" {
  display_name = "devbox-platform"
}

resource "azuread_service_principal" "devbox" {
  client_id = azuread_application.devbox.client_id
}

resource "azuread_application_federated_identity_credential" "devbox" {
  application_id = azuread_application.devbox.id
  display_name   = "devbox-platform"
  issuer         = local.issuer
  subject        = "devbox:platform"
  audiences      = ["api://AzureADTokenExchange"]
}

resource "azurerm_role_assignment" "devbox" {
  scope                = data.azurerm_subscription.current.id
  role_definition_name = "Reader" # narrow this to what agents need
  principal_id         = azuread_service_principal.devbox.object_id
}

output "client_id" {
  value = azuread_application.devbox.client_id
}
```

Then add the tenant and client IDs to the runner:

```yaml
spec:
  cloudIdentities:
    - name: azure-dev
      default: true
      azure:
        tenantId: 00000000-0000-0000-0000-000000000000
        clientId: 11111111-1111-1111-1111-111111111111
```

{% /tab %}

{% /tabs %}

A runner can have several identities. See [Cloud identities](/plural-features/workbenches/devboxes/integrations#cloud-identities) for every field, and how each one appears in the box.

{% callout severity="warning" %}
Your cloud must be able to fetch the issuer's public keys from your main Plural host, under `/oidc/`. If that host is private, [publish that path](#private-and-split-horizon-hosting) first, or the exchange fails.
{% /callout %}

### What's in the token

| Claim | Value |
| --- | --- |
| `iss` | `https://<your Plural host>/oidc/devboxes/<devbox ID>`, unique to the runner |
| `sub` | `devbox:<runner name>` |
| `aud` | `sts.amazonaws.com` on AWS, `api://AzureADTokenExchange` on Azure, or your workload identity provider on Google Cloud |
| `user` | The email of the instance's owner |
| `workbench` | The workbench the instance belongs to |
| `instance` | The instance's ID |
| `repositories` | The repositories the instance was started with |

The subject is the same for every instance of a runner, so trusting it trusts everyone who can start one. To be more specific:

- **On AWS,** the devbox, instance, workbench and user are also session tags. You can use them in policies, such as `aws:PrincipalTag/workbench`.
- **On Google Cloud,** map `workbench` or `user` to an attribute, and grant access to that attribute rather than the subject.
- **On Azure,** use a separate runner and app registration for each level of access.

### Private and split-horizon hosting

AWS, Google Cloud and Azure fetch the issuer's keys over the internet. They're served on your main Plural host, not on the [agent host](/security/network-security#split-horizon), so a private main host needs one exception: publish `/oidc/` at the same hostname, and keep every other path private. For example, use a public DNS record and load balancer that only route that path, while your internal DNS still resolves to the private one.

This path only serves public keys and discovery metadata. Plural rotates the keys about every 30 days, so don't rely on a copy you uploaded to your cloud.

## Secrets you add yourself

You can pass a Kubernetes secret to a runner with `spec.env`. Its value is read when an instance wakes, and isn't stored in the runner's snapshot. But agents, terminals and any code in the box can read it, so prefer a cloud identity or an SCM connection where one would work.

```yaml
spec:
  env:
    - name: SANDBOX_API_KEY
      valueFrom:
        secretKeyRef:
          name: devbox-secrets
          key: sandbox-api-key
```

Also avoid logging in to other services inside the box, for example with `aws configure`. That saves the credential in the home directory, where it stays when the instance is suspended.

## When an instance ends

Plural stops accepting the instance's Plural token immediately, and stops issuing new credentials for it. Cloud credentials it already exchanged work until they expire, as your cloud issued them. AWS sessions last an hour by default; to shorten that, set `durationSeconds` on the identity, to at least 900.

Deleting the runner disables its issuer, so your cloud can no longer verify its tokens.

## Designing for least privilege

- **Use a runner per level of access.** Every instance of a runner gets all of its cloud identities. Use [`spec.bindings`](/plural-features/workbenches/devboxes#attaching-a-devbox-to-a-workbench) to control who can attach each one to a workbench, since the workbench's members can then start instances on it.
- **Put limits in the cloud role itself.** Start with read-only access to a development account. Don't rely on `sessionPolicy`, which isn't currently applied.
- **Send changes through Git.** Let agents open pull requests, and let your pipelines hold the permission to apply them.
- **Keep [egress rules](/plural-features/workbenches/devboxes/egress) tight.** They limit where anything that can be read in the box could be sent.
