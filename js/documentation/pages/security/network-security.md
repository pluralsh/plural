---
title: Network security
description: Compare the ways to host Plural, and what each one exposes to the internet
---

## Overview

Plural never needs to connect into your workload clusters. Their agents make every connection, outbound over HTTPS and WebSockets, so you don't need to expose their API servers or open inbound ports. The question left is where the control plane sits, and who can reach it.

There are two kinds of client:

- **Agents** on your clusters, which need the agent API and the Kubernetes agent server (KAS). KAS holds the tunnels that carry dashboard and `kubectl` traffic.
- **People and automation**, which need the UI, the full API and login. For `kubectl`, they also need KAS.

## Choosing a hosting model

| | Private | Public | Split horizon |
| --- | --- | --- | --- |
| UI and admin API | Private network | Internet | Private network |
| Agent API | Private network | Internet | Internet |
| KAS | Private network | Internet | Internet |
| Clusters in other networks | Need peering or a VPN | Work anywhere | Work anywhere |
| Hosted CI and webhooks | Need extra setup | Work directly | Webhooks work, CI needs extra setup |
| Best for | Everything on one connected network, or strict isolation | Getting started, or teams without a shared private network | Most production fleets |

These apply when you host Plural yourself. With [Plural Cloud](/getting-started/first-steps/plural-cloud), we host the control plane, and your clusters connect out to it in the same way.

## Private network

Everything is on an internal load balancer, and nothing is reachable from the internet.

{% mermaid %}
flowchart LR
    subgraph private[Your private network]
        admins[Admins] --> plural[UI, API and KAS]
        agents[Workload cluster agents] --> plural
    end
{% /mermaid %}

Use an internal ingress class for both the console and KAS:

```yaml
ingress:
  ingressClass: internal-nginx
  console_dns: console.internal.example.com
  kas_dns: kas.internal.example.com

kas:
  ingress:
    ingressClass: internal-nginx
    kas_dns: kas.internal.example.com
```

Consider these before you choose it:

- **Every cluster needs a route in**, by peering, a transit gateway or a VPN.
- **Hosted services can't call in.** Webhooks from a SaaS source control provider won't arrive, and CI must run on runners inside your network to use the [token exchange](/security/federated-credentials#the-token-exchange-api).
- **Plural still makes outbound requests,** for example to your Git provider and to the issuers of your federated credentials. To restrict those as well, see [Sandboxing your cluster](/getting-started/advanced-config/sandboxing).

## Public network

The UI, API and KAS are on a public load balancer. This is the default, and the simplest to run. Every request is still authenticated, but anyone can reach the login page and API.

{% mermaid %}
flowchart LR
    admins[Admins] --> plural[UI, API and KAS]
    ci[Hosted CI and webhooks] --> plural
    agents[Workload cluster agents] --> plural
{% /mermaid %}

To harden it:

- **Log in through your identity provider,** with [OIDC](/getting-started/advanced-config/sandboxing#bring-your-own-oidc) and multi-factor authentication.
- **Allowlist source ranges** at the load balancer or ingress: your office or VPN, and the NAT gateways of your clusters.
- **Put a WAF in front.** It must support long-lived WebSockets, which KAS and the UI both use.
- **Set `proxyHops`** if there's more than one proxy, so rate limits and audit logs see the real client. See [Client IPs behind proxies](/getting-started/advanced-config/network-configuration#client-ips-behind-proxies).

## Split horizon

The UI and admin API stay private, and a second public hostname serves only what agents need. This is what we recommend for most production fleets: clusters can run anywhere, and the admin API isn't on the internet.

{% mermaid %}
flowchart LR
    admins[Admins on VPN] --> main
    agents[Workload cluster agents] --> ext
    agents --> kas
    hooks[Source control webhooks] --> ext
    subgraph internal[Internal load balancer]
        main[Admin host: UI, full API, login]
    end
    subgraph public[Public load balancer]
        ext[Agent host: only /ext]
        kas[KAS host: agent tunnels]
    end
{% /mermaid %}

Setting `externalIngress.hostname` creates the agent host:

```yaml
ingress:
  ingressClass: internal-nginx # private
  console_dns: console.example.com
  kas_dns: kas.example.com

externalIngress:
  ingressClass: nginx # public
  hostname: console-ext.example.com

kas:
  ingress:
    ingressClass: nginx # public
    kas_dns: kas.example.com
```

The agent host only routes paths under `/ext`. These include the agent API, tarballs, Terraform state and incoming webhooks. [Workload cluster federation](/security/credentials-model#workload-clusters) is under `/ext` too, so agents don't need the admin host to authenticate.

[Split Agent/Admin APIs](/getting-started/advanced-config/split-agent-admin-apis) has the full guide, including how to move an existing installation safely and how to reach the admin host over Tailscale.

### CI in a split-horizon setup

The [token exchange](/security/federated-credentials#the-token-exchange-api) for CI and the API it unlocks are both on the private admin host. GitHub-hosted runners can't reach them by default. You can either:

- run those jobs on self-hosted runners inside your network, or
- join the job to your VPN before it authenticates, for example with Tailscale's GitHub Action.

### Narrowing it further

- **Allowlist your clusters' NAT gateways** on the agent and KAS hosts. Include your source control provider's webhook ranges on the agent host.
- **Remember that KAS also serves `kubectl`.** If you allowlist its host, include the networks your users connect from.

## Traffic to allow

| From | To | Port | Needed for |
| --- | --- | --- | --- |
| Workload clusters | Agent host, or the main host if you don't split them | 443 | Agent API, federation, tarballs, Terraform state |
| Workload clusters | KAS host | 443, with WebSockets | Kubernetes dashboard, `kubectl` |
| People | Main host | 443, with WebSockets | UI and API |
| People | KAS host | 443 | `kubectl` through Plural |
| Source control provider | Agent host, or the main host if you don't split them | 443 | Webhooks |
| Plural | Git, Helm and OCI registries, and OIDC issuers | 443 | Fetching sources and verifying tokens |

No rule allows traffic into a workload cluster, because none is needed.
