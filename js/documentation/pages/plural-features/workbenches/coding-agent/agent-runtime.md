---
title: Configure an agent runtime
description: Choose which coding agent your workbenches run, and where and how it runs
---

## Overview

An `AgentRuntime` tells Plural which coding agent to run, on which cluster and with what resources. You create it on a cluster running the deployment operator, then select it in a workbench's [coding agent step](/plural-features/workbenches/coding-agent#enabling-the-coding-agent).

By default, each run gets its own pod in the runtime's target namespace. You can also [run the agent in a devbox](#use-a-devbox-as-the-runner).

## Create an AgentRuntime

With `aiProxy: true`, requests go through the Console's AI proxy, so the agent doesn't need its own provider API key. The Console does need a provider, see [Configure AI model access](/plural-features/workbenches/configure-ai-model-access).

```yaml
apiVersion: deployments.plural.sh/v1alpha1
kind: AgentRuntime
metadata:
  name: codex-default
  namespace: plrl-agents
spec:
  targetNamespace: plrl-agents
  type: CODEX
  default: true
  aiProxy: true
  config:
    codex:
      # if not using ai proxy, can provide an explicit token
      # apiKeySecretRef:
      #   name: ai-config
      #   key: openai
      model: gpt-5.6-terra
```

`type` is one of `CLAUDE`, `CODEX`, `OPENCODE`, `GEMINI`, `PI` or `CUSTOM`. Once the runtime is deployed, it appears in the workbench's **Select runtime** dropdown.

To limit which repositories the runtime can be used with, list them in `spec.allowedRepositories`. Workbenches then choose from that list instead of entering URLs.

For every field, see the [AgentRuntime API reference](/api-reference/kubernetes/agent-api-reference#agentruntimespec).

## Tune runtime resources

`AgentRuntime` accepts a pod template so you can set CPU/memory requests and limits for the agent container. Use the `default` container name to target the main agent container.

```yaml
apiVersion: deployments.plural.sh/v1alpha1
kind: AgentRuntime
metadata:
  name: claude-default
  namespace: plrl-agents
spec:
  targetNamespace: plrl-agents
  type: CLAUDE
  template:
    spec:
      containers:
        - name: default
          resources:
            requests:
              cpu: "1"
              memory: 2Gi
            limits:
              cpu: "4"
              memory: 8Gi
```

If you enable a browser sidecar, use `spec.browser.container.resources` to tune the browser container resources.

## Add network policies for the runtime

Agent runs execute inside `spec.targetNamespace`, so apply NetworkPolicies in that namespace. Use an empty `podSelector` to apply the policy to all pods in the namespace.
For more background on how NetworkPolicies work, see the Kubernetes [Network Policies documentation](https://kubernetes.io/docs/concepts/services-networking/network-policies/).

```yaml
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata:
  name: agent-runtime-egress
  namespace: plrl-agents
spec:
  podSelector: {}
  policyTypes:
    - Egress
  egress:
  - to:
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: kube-system
      podSelector:
        matchLabels:
          k8s-app: kube-dns
    ports:
    - protocol: UDP
      port: 53
    - protocol: TCP
      port: 53
  - to:
    - namespaceSelector:
        matchLabels:
          kubernetes.io/metadata.name: egress
      podSelector:
        matchLabels:
          app: egress-proxy
    ports:
    - protocol: TCP
      port: 3128
```

Replace the namespace selectors and pod selectors with the destinations your agents must reach (SCM, AI endpoints, package registries, etc.).

## Use a devbox as the runner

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

## Enable Docker-in-Docker

If your agent needs to build images or run containers, enable DinD in the runtime:

```yaml
spec:
  dind: true
```

## Prebake repositories and mise toolchains

Point `spec.repositoryImage` at an OCI image of precloned (and optionally precompiled) git repositories so bootstrap copies locally instead of `git clone`. The published Console image is `docker.io/pluralsh/console-repos`. To build your own, extend `docker.io/pluralsh/repository-prebake` and `RUN prebake` in a normal Dockerfile.

See [Prebaked repositories](/plural-features/workbenches/coding-agent/repository-prebake) for image layout, how to extend the base image, precompile, and mise / `readOnlyRootFilesystem`.

## Enable codebase memory persistence

Agent runtimes include the `codebase-memory-mcp` server for graph-backed code search. By default, its indexes are stored only in the agent pod cache and generated `.codebase-memory/` artifacts are excluded from commits.

Set `spec.memory: true` to enable team-shared memory persistence by default:

```yaml
spec:
  memory: true
```

When enabled, agents index repositories with persistent artifact export enabled, allowing `.codebase-memory/graph.db.zst` and the related `.gitattributes` update to be committed so future runs can bootstrap from the shared graph. Leave this unset or `false` if you want every run to keep its codebase-memory index local to the runtime cache.
