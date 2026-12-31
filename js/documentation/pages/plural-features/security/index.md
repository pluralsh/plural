---
title: Security
description: How Plural authenticates clusters, automation and people, and how to lock down access to it
---

## Overview

Plural manages your whole fleet, so how it's authenticated and who can reach it matter. Its security model rests on four ideas:

- **Credentials are ephemeral.** Clusters, controllers and automation prove who they are with an identity they already have, and exchange it for a token that lasts minutes to an hour.
- **Nothing dials into your clusters.** Agents connect out to the control plane, which never needs a kubeconfig or a route to a workload cluster.
- **Elevated access is temporary.** People work with low standing permissions, and escalate for a limited time, with approval, when they have to act.
- **The public surface is as small as you want it.** You can keep the UI and admin API private and expose only what agents need.

## In this section

| Page | Read it to |
| --- | --- |
| [Credentials model](/plural-features/security/credentials-model) | Understand how the management cluster and workload clusters authenticate to Plural |
| [Federated credentials](/plural-features/security/federated-credentials) | Give CI and your own workloads access to the Plural API without storing a token |
| [Devbox credentials](/plural-features/security/devbox-credentials) | Understand how coding agents use Git, Plural and your cloud without holding long-lived secrets |
| [Temporary credentials](/plural-features/security/temporary-credentials) | Set up approved, time-limited access for people |
| [Network security](/plural-features/security/network-security) | Choose how to host Plural, and what to expose |

## Related

- [Projects and multi-tenancy](/plural-features/projects-and-multi-tenancy) covers dividing a fleet between teams.
- [Policy enforcement](/plural-features/policy-management) covers guardrails written in Rego.
- [Plural security certifications](/resources/security) lists our certifications.
