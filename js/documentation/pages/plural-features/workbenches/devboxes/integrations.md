---
title: Devbox integrations
description: The browser, the Plural MCP server and cloud identities available to coding agents in devboxes
---

## Overview

Every coding agent session in a devbox gets a set of MCP servers, so agents can work with more than the files in the box:

| MCP server | What agents get | Configured by |
|---|---|---|
| `plural-workbench` | The workbench's tools: Plural's own capabilities and your integrations | The workbench the instance belongs to |
| `devbox` | Pull requests and CI: `create_pull_request`, `create_linked_pull_requests`, `list_pull_requests`, `getPRState`, `getCILogs` and `reactToComment` | Always on |
| `playwright` | The box's browser | The environment image |

The `plural-workbench` and `devbox` servers are HTTP MCP servers; an agent that doesn't support HTTP MCP runs without them. The runner has no field for other MCP servers.

## Pull requests

Agents open pull requests with the `devbox` server's `create_pull_request` tool, or `create_linked_pull_requests` for a change across repositories, which ties each one to the thread and instance that made it. The egress gateway refuses pull requests opened any other way, through the SCM's API or CLI (`gh pr create`, `glab mr create`, curl): it answers with a 403 whose message tells the agent to push its branch and call the tool, and the box's default `AGENTS.md` says the same. Reading pull requests, CI and reviews through the API is unaffected.

Agents name their branches `devbox/<short-description>` after the change. A thread's worktrees start on a placeholder branch, `devbox/<thread-id>`, which the agent renames before it pushes. The pull request tools refuse a placeholder branch and tell the agent how to rename it. The Create PR button renames it for you. The tools also require the branch to merge into, as `base`.

To let agents open pull requests through the API instead (one whose agent lacks HTTP MCP, say), set `DEVBOX_ALLOW_DIRECT_PULL_REQUESTS=true` on the `devbox-gateway`. Plural then records those pull requests against the instance, but not the thread.

## The Plural MCP server

The `plural-workbench` MCP server gives agents the tools of the workbench the instance belongs to. Configure them on the workbench, not the runner: Plural-native capabilities (services, stacks, Kubernetes, pod logs and so on) and your integrations (observability, ticketing, chat, web search with [Exa](/plural-features/workbenches/integrations/tools/exa)). See [Setting up a workbench](/plural-features/workbenches/configuration) and [Workbench tools](/plural-features/workbenches/integrations/tools).

Agents call these tools as the instance's owner, so they see what the owner may see in Plural, and the workbench's [policies](/plural-features/policy-management/workbench-policies) apply to every call, the same as in a workbench job.

Integrations backed by another MCP server ([custom MCP servers](/plural-features/workbenches/integrations/tools/mcp), [Linear](/plural-features/workbenches/integrations/tools/linear), [Atlassian](/plural-features/workbenches/integrations/tools/atlassian) and Exa) are passed on too. Plural Console makes the calls, so their credentials never reach the box:

* Tools the server marks read-only, with MCP's `readOnlyHint` annotation, run directly.
* Any other tool needs approval on every call, whatever the thread's autonomy level. Only owners who can write the workbench get these tools.

An agent's tools are set when its session starts. If a server can't be reached then, the session starts without its tools.

## The browser

A devbox can run a Chromium browser that agents drive and you can watch:

```yaml
spec:
  browser:
    enabled: true
```

With `browser.enabled`, Plural Console shows the **Browser** tab in the instance's panel, where you see the page the agent is on, interact with it, or pick an element on it to hand to the agent in your next prompt. The browser starts when it's first used and stops after 15 minutes idle.

Agents drive it through the `playwright` MCP server, which the box adds to every session when its image ships a browser: Chromium, Xvfb, a display streamer and Playwright MCP. Both of Plural's images (`devbox-fat` and `devbox-minimal`) do. Screenshots the agent takes are saved under `~/.playwright-mcp` in the instance's home, and show in the transcript as links that open in the files panel.

The browser runs inside the box, so it follows the runner's [egress rules](/plural-features/workbenches/devboxes/egress). An app under development that signs in with Google or GitHub, say, needs those [sign-in providers](/plural-features/workbenches/devboxes/egress#sign-in-providers) opened.

## Cloud identities

A runner can give instances identities in AWS, GCP or Azure, so agents can call cloud APIs without static keys. Console issues each instance an OIDC token, which the cloud exchanges for short-lived credentials:

```yaml
spec:
  cloudIdentities:
    - name: aws
      default: true
      aws:
        roleArn: arn:aws:iam::123456789012:role/devbox
    - name: gcp
      gcp:
        workloadIdentityProvider: projects/123456789/locations/global/workloadIdentityPools/devbox/providers/plural
        serviceAccount: devbox@acme-dev.iam.gserviceaccount.com
    - name: azure
      azure:
        tenantId: 00000000-0000-0000-0000-000000000000
        clientId: 11111111-1111-1111-1111-111111111111
```

| Field | What it does |
|---|---|
| `name` | The identity's name, a DNS label |
| `default` | The default identity, at most one, whose credentials are in the environment |
| `aws` | `roleArn`, and optionally `durationSeconds` (900 to 43200) |
| `gcp` | `workloadIdentityProvider` and `serviceAccount` |
| `azure` | `tenantId` and `clientId` |
| `extraHosts` | API hosts to allow only while this identity is attached |

Up to 16 identities. Set exactly one cloud on each. In the box, each identity gets an AWS profile in `~/.aws/config`, a GCP external account credentials file, or an Azure environment file; the default one also sets the cloud's usual environment variables (`AWS_*`, `GOOGLE_APPLICATION_CREDENTIALS`, `AZURE_*`).

The cloud trusts Console's OIDC issuer: configure an IAM OIDC identity provider and a role trust policy in AWS, a workload identity pool and provider in GCP, or a federated credential on an app registration in Azure. The devbox's page in **Settings → AI → Devboxes** has snippets for each. See [Devbox credentials](/security/devbox-credentials#cloud-access-with-oidc-federation) for how the federation works, the token's claims, and what to expose if your Plural host is private.

An identity also opens its cloud's APIs in the [egress rules](/plural-features/workbenches/devboxes/egress#cloud-apis), and the token exchange hosts it needs.
