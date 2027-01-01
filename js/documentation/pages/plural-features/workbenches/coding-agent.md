---
title: Coding agent
description: Give workbench agents the ability to read and write code in your repositories
---

## Overview

The coding agent extends a workbench with the ability to read source code, propose changes, and open pull requests. When enabled, the agent can go from "I found a problem" to "here is a PR that fixes it" in a single job run — without manual intervention.

Coding capabilities are optional. Workbenches that are purely operational (querying metrics, triaging alerts, summarizing Kubernetes state) do not need a coding agent configured.


## Prerequisites

Deploy an `AgentRuntime` on a cluster running the deployment operator before enabling coding in a workbench. By default, the coding agent runs in its harness pod. You can also configure a runtime to run the agent inside a dedicated devbox instance.

See **[Configure an AgentRuntime](/plural-features/workbenches/ai-agent)** for full setup instructions, including:

* Deploying the `AgentRuntime` CRD with your AI provider credentials (Claude, OpenCode, or Gemini)
* Tuning pod resource requests and limits
* Configuring network policies for the agent namespace

Once an `AgentRuntime` is deployed and set as `default: true` (or you have at least one runtime available), it will appear in the workbench coding agent step.

### Using a devbox as the runner

Upgrade Console, KAS, the deployment operator and its gateway, the agent harness, and the devbox image before enabling this runner. Existing runtimes continue to use their harness pods by default.

Attach a devbox to the workbench, then set the runtime's `spec.runner.devbox` to its registered name. The devbox and the runtime must be on the same cluster. Choose an agent and repository the devbox supports. [Attach a devbox to a workbench](/plural-features/workbenches/devboxes#attaching-a-devbox-to-a-workbench).

```yaml
apiVersion: deployments.plural.sh/v1alpha1
kind: AgentRuntime
metadata:
  name: workbench-codex
spec:
  type: CODEX
  targetNamespace: agents
  runner:
    type: devbox
    devbox: engineering
```

Select this runtime as the workbench's coding agent. Each run gets its own instance and root thread. To start from a saved environment, set `spec.runner.snapshot` to the ID of a ready snapshot from that devbox and workbench.

For a reusable snapshot, start its source instance with SCM egress authorization enabled and a devbox allowlist containing only the run’s repository. Keep template preclones and all checkouts on that repository. Widening the source instance’s allowlist permanently disqualifies it as a seed for managed runs. Take a new snapshot from a newly scoped instance when an older snapshot has no recorded repository scope.

The harness pod coordinates the run and monitors its pull request when babysitting is enabled. The devbox provides the coding agent, its credentials and its checkout. Open the run from the workbench to view its native transcript or send a follow-up on the same thread. **Agent run details** opens the run's plan, analysis and controls.

Cancelling a run during provisioning or an active turn ends its dedicated instance and removes its live transcript. Cancelling between turns preserves a resumable thread. The run summary retains analysis and pull requests that were already recorded.

## Enabling the coding agent

In the workbench creation wizard, navigate to **Step 3: Coding agent** and select a runtime from the **Select runtime** dropdown.

![](/assets/workbenches/workbench-coding-agent-step.png)

### Mode

| Mode | What the agent can do |
|---|---|
| **Analyze** | Read source code, reason about it, and include code-level findings in job conclusions. Cannot commit changes or open PRs. |
| **Write** | Everything in Analyze, plus: commit changes and open pull requests against the configured repositories. |

Start with **Analyze** mode if you are not yet sure the agent will produce good output. You can switch to **Write** later once you have seen the quality of its analysis in real jobs.

### Allowed repositories

Specify the repositories the agent is permitted to read or write. Enter each as a valid Git clone URL (e.g. `https://github.com/acme/infra.git`).

If the selected runtime has a pre-configured allow-list of repositories, you will be prompted to select from that list rather than entering URLs manually.

{% callout severity="info" %}
The agent only accesses the repositories you list here. Narrow this list to what the workbench actually needs — a cost-analysis workbench does not need write access to your infra repo.
{% /callout %}

### Babysitting (Write mode only)

When **Enable babysitting** is on, the agent opens a pull request and then continues to monitor it — watching for PR review comments and CI failures and pushing additional commits to address them. The session ends automatically when the PR is merged or when the session times out.

This is useful for:

* Iterating on a change until CI is green without manual re-runs
* Automatically incorporating reviewer feedback as follow-up commits
* Letting the agent drive a change to completion while humans stay in the review loop

With babysitting off, the agent opens a pull request and exits, leaving your normal review process to handle the rest.


## How coding shows up in job results

When a job completes with Write mode and the agent has opened pull requests, they appear in the job's **Result** panel under **Pull requests**. Each entry links directly to the PR in your SCM provider.

![](/assets/workbenches/workbench-fix-created.png)
![](/assets/workbenches/workbench-conclusion-dashboard.png)
![](/assets/workbenches/workbench-conclusion-dashboard-prs.png)



## Combining coding with operational capabilities

The most powerful workbench configurations pair operational capabilities with a coding agent:

* **Kubernetes + Pod logs + Write mode** — investigate a crashing service, identify the offending configuration, and open a PR against the GitOps repo to fix it
* **Stacks + Write mode** — detect drift in Terraform state and open a PR to reconcile the IaC definition
* **Vulnerabilities + Write mode** — scan for CVEs in Plural-managed services and open PRs to bump affected dependency versions in the relevant repos

In these patterns, the agent moves through a full remediation loop: observe, diagnose, fix, and create a reviewable artifact — all within a single workbench job.
