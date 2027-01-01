---
title: Background Coding Agent
description: Let workbenches read your code, propose fixes and open pull requests from your own clusters
---

## Overview

The background coding agent lets a workbench read source code, make changes and open pull requests. With it enabled, a single job can go from "I found a problem" to "here is a PR that fixes it", without anyone stepping in.

Each run happens in the background on one of your own clusters, using the coding agent you choose. When the work is done, you review the result as a normal pull request.

The coding agent is optional. Workbenches that only query metrics, triage alerts or summarize Kubernetes state don't need one.

### Why use it

* **Runs inside your security perimeter** — agents run in your Kubernetes clusters, under your network policies.
* **Works with the models you've approved** — the built-in AI proxy translates between API formats, so Claude Code can run even if your organization has only approved OpenAI.
* **Scales out** — hand work to several agents at once, then review their pull requests as they finish.

### What it's good for

* **Security and maintenance** — fix vulnerabilities, update dependencies and their lockfiles, and address policy or compliance findings.
* **Infrastructure changes** — resize databases in Terraform, or apply small, targeted changes across environments.
* **Application changes** — add features, update API contracts and frontends, and generate documentation.
* **Investigation and validation** — find a root cause in the code, or run containerized tests and headless browser checks.

## Supported agents

| Agent | Runtime type |
|---|---|
| Claude Code | `CLAUDE` |
| Codex | `CODEX` |
| OpenCode | `OPENCODE` |
| Gemini | `GEMINI` |
| Pi | `PI` |
| Your own agent | `CUSTOM` |

## Before you begin

You need:

* An `AgentRuntime` on a cluster running the deployment operator. It defines which coding agent runs, and where. See [Configure an agent runtime](/plural-features/workbenches/coding-agent/agent-runtime).
* A [source control connection](/getting-started/how-to-use/scm-connection) with access to the repositories the agent will work on.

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

## Follow a run

Coding agent runs appear in the job's activity as the workbench starts them. Open a run to see its progress, send a follow-up where the run supports it, or cancel it.

* In **Analyze** mode, the agent's findings feed into the job's conclusion.
* In **Write** mode, the pull requests it opened also appear in the job's **Result** panel under **Pull requests**, with links to your SCM provider.

![](/assets/workbenches/workbench-fix-created.png)
![](/assets/workbenches/workbench-conclusion-dashboard.png)
![](/assets/workbenches/workbench-conclusion-dashboard-prs.png)

## Combining coding with operational capabilities

The most powerful workbench configurations pair operational capabilities with a coding agent:

* **Kubernetes + Pod logs + Write mode** — investigate a crashing service, identify the offending configuration, and open a PR against the GitOps repo to fix it
* **Stacks + Write mode** — detect drift in Terraform state and open a PR to reconcile the IaC definition
* **Vulnerabilities + Write mode** — scan for CVEs in Plural-managed services and open PRs to bump affected dependency versions in the relevant repos

In these patterns, the agent moves through a full remediation loop: observe, diagnose, fix, and create a reviewable artifact — all within a single workbench job.

## Next steps

* [Configure an agent runtime](/plural-features/workbenches/coding-agent/agent-runtime) — choose an agent, set its resources and network access, or run it in a devbox.
* [Prebaked repositories](/plural-features/workbenches/coding-agent/repository-prebake) — start runs faster by skipping the clone and compile.
* [Remote browser setup](/plural-features/workbenches/coding-agent/remote-browser) — let the agent run browser tests.
