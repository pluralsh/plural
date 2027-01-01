---
title: Workbenches
description: Configurable AI agent environments for automated infrastructure operations
---

## Overview

Workbenches are named, project-scoped environments for running AI-driven operations against your infrastructure. Each workbench bundles a system prompt, a set of capabilities, connected tools, and automation triggers into a reusable workspace.

At runtime, a **job** is created — the agent executes using the configured capabilities and tools, emitting a live stream of activities as it works. When finished, it produces a structured conclusion that can include summaries, dashboards, follow-up todos, topology pointers, and opened pull requests.

![](/assets/workbenches/workbenches-overview.png)

## Built on Plural AI

Workbenches are the main feature of Plural AI, which also powers insights, chat and [background coding agents](/plural-features/workbenches/coding-agent) across the platform. It's designed around a few principles:

* **Bring your own LLM** — use the provider your enterprise has already approved, without Plural sitting in the middle. See [Configure AI model access](/plural-features/workbenches/configure-ai-model-access).
* **Self-hostable** — keep full data sovereignty. Plural isn't an AI lab, and doesn't train on your data.
* **Always-on troubleshooting** — failed Kubernetes services, failed Terraform runs and other misfires are investigated consistently and summarized as insights, so you can skip the manual digging and fix the issue.
* **Remote coding agents on Kubernetes** — run coding agents in parallel on your existing clusters, with Plural handling scheduling and the developer experience.

## Core concepts

### Workbench

The parent configuration object. It defines the agent's identity (name, system prompt), the project it belongs to, the agent runtime to use, which capabilities are enabled, which tools are attached, and who has access.

### Job

A single run of the agent against a prompt. Each job has a status (`pending`, `running`, `complete`, `failed`) and a streaming activity log you can follow in real time. See [Running workbench jobs](/plural-features/workbenches/running-jobs).

### Integrations

Outside systems a workbench can use: tools the agent calls during a job, webhooks that deliver alerts and issue events, and chatbots that start a job from Slack or Microsoft Teams. See [Integrations](/plural-features/workbenches/integrations).

### Skills

Instruction files that extend what the agent knows how to do. Skills can be loaded from a Git repository or defined inline in the workbench. They are included in the agent's context alongside the system prompt.

## How jobs can be run

Jobs can be started on demand or automatically:

* **UI** — Open a workbench, go to the **Launch** tab, and submit a prompt. See [Running workbench jobs](/plural-features/workbenches/running-jobs).
* **API** — Create a job with the Console REST API or GraphQL (`createWorkbenchJob`). See [CreateWorkbenchJob](/api-reference/rest/CreateWorkbenchJob) and the [GraphQL API](/api-reference/graphql).
* **Automatically** — Jobs can also fire without a manual prompt:
  * [Webhook triggers](/plural-features/workbenches/automation#webhook-triggers) — observability alerts and issue tracker events
  * [Cron schedules](/plural-features/workbenches/automation#cron-schedules) — recurring prompts on a crontab
  * [Chatbots](/plural-features/workbenches/integrations/chatbots) — @mention the workbench bot in Slack or Microsoft Teams to start a job

Webhook, cron, and chatbot bindings are configured on the workbench. See [Automating workbench jobs](/plural-features/workbenches/automation) for webhook and cron setup.

## Getting started

Before you start, [configure AI model access](/plural-features/workbenches/configure-ai-model-access) so Plural can reach your LLM provider.

1. Navigate to **Workbenches** in the Plural Console sidebar.
2. Click **Create workbench** and step through the [creation wizard](/plural-features/workbenches/configuration).
3. (Optional) Set up shared [tools](/plural-features/workbenches/integrations/tools) your workbench can call.
4. Run your first job from the workbench's **Launch** tab.
