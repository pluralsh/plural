---
title: Network configuration
description: Modifying ingress controller and setting up public/private endpoints for your console
---

## Overview

There are a few strategies you can take to harden the network security of your console or align it with how you typically secure Kubernetes ingresses. We'll note a few of these here.

## Bringing Your Own Ingress

Our Helm chart can reconfigure the ingress class for your console. This could be useful if you already have an ingress controller with CIDR ranges and WAF setups built in. The Helm values change is relatively simple:

```yaml
ingress:
  ingressClass: <new-ingress-class>
  # potentially you might also want to add some annotations
  annotations:
    new.ingress.annotations: <value>

kas:
  ingress:
    ingressClass: <new-ingress-class>
```

Management clusters created with `plural up` serve the `nginx` and `internal-nginx` classes with Traefik. If yours still runs ingress-nginx, see [Migrating from ingress-nginx to Traefik](/getting-started/advanced-config/ingress-migration).

Both KAS and the console leverage websockets for some portion of their functionality. In the case of the console, the websockets are also far more performant with connection stickiness in place. Some ingress controllers have inconsistent websocket support (or require paid versions to unlock it), which is worth keeping in mind.

Also, we configure the ingresses with cert-manager by default. Some orgs will set a wildcard cert at the ingress level, in which case you'd want to disable the ingress-level certs.

## Public/Private Ingress

Another setup we support is splitting the console ingress between public and private. This allows you to host the entirety of the Console's API in a private network, while exposing only the subset the deployment agents need to poll our APIs. These APIs are minimal; they only provide:

- read access to the services deployable to an agent
- a ping endpoint for a given cluster sending the cluster version and a timestamp
- the ability to update the components created for a service by an agent

This is a relatively easy way to ensure network connectivity to end clusters in a pretty broad network topology, but there are of course other more advanced setups a team can attempt. The basic setup for this is as follows:

```yaml
ingress:
  ingressClass: internal-nginx # or another private ingress controller

externalIngress:
  hostname: console-ext.your.subdomain # or whatever you'd like to rename it
```

This will create a second, limited ingress exposing only the APIs listed above via path routing. In this setup, we'd also recommend you leave the KAS service on a similar network as the external ingress. See [Split Agent/Admin APIs](/getting-started/advanced-config/split-agent-admin-apis) for a full walkthrough, including moving an existing console and reaching the private console over Tailscale.

There are still additional tactics you can use to harden this setup. For instance, adding CIDR ranges for the NAT gateways of all the networks your target clusters reside on can provide robust firewalling for the ingresses you've configured.

## Client IPs Behind Proxies

The console uses client IPs in some of its rate limits and in its audit logs. Behind a proxy, it reads that IP from the `X-Forwarded-For` header. Clients can send this header themselves, so only the entries your own proxies append to it can be trusted. `X-Real-IP`, `X-Client-IP` and `Forwarded` are ignored.

By default, the console takes the last address in the header, or the one before it if the last is private. This suits an ingress controller, with or without a load balancer with private addresses in front of it. In other setups, a proxy can be mistaken for the client, so all of your users share one rate limit, or clients can make up their IP. For those, set `console.config.proxyHops` in the Helm values to the number of entries your proxies append:

```yaml
console:
  config:
    proxyHops: 2
```

| Setup | `proxyHops` |
| --- | --- |
| Ingress controller only (nginx, Traefik) | leave unset |
| AWS ALB in front of an ingress controller which appends to the header | leave unset, or `2` |
| AWS ALB directly to the console, clients on the internet | leave unset, or `1` |
| Any single proxy which appends to the header, clients on a private network | `1` |
| Google Cloud application load balancer directly to the console (it appends the client's address and its own) | `2` |
| CDN in front of a single proxy which appends to the header | `2` |
| CDN in front of an ALB and an ingress controller, which both append to the header | `3` |
| No proxy at all, clients connect directly | `0` |

Every proxy behind the first one has to append to the header, rather than overwrite it, or the client's address is lost before it reaches the console. Ingress controllers overwrite it by default: with ingress-nginx, set `use-forwarded-headers` and `compute-full-forwarded-for`, and with Traefik, add the upstream proxy's ranges to the entrypoint's `forwardedHeaders.trustedIPs`.

Don't set `proxyHops` higher than the number of entries your proxies append, since clients could then choose the IP they're seen as. To check your setup, compare the IPs in the console's audit logs with your own.

## Private Helm and OCI Registries

The console fetches charts from the Helm and OCI repositories your users configure, so it checks the addresses their hosts resolve to before calling them. This includes any host a repository redirects to, downloads charts from, or gets its tokens from.

By default, a registry on a private address just works. A registry on a public address can only send the console to a private one if the console is hosted privately itself, meaning its own hostname resolves only to private addresses.

To limit which private hosts can be called, list them in the Helm values, as exact hosts or as suffixes with a leading dot:

```yaml
console:
  config:
    privateRegistries:
      - charts.internal.example.com
      - .svc.cluster.local
```

| Address | `privateRegistries` empty | `privateRegistries` set |
| --- | --- | --- |
| Public | allowed | allowed |
| Private | allowed for private registries, or if the console is hosted privately | only if listed |
| Loopback | refused | only if listed |
| Cloud metadata and link-local | refused | refused |

Once set, every private host involved has to be listed, even if the console is hosted privately. Entries are hostnames without a scheme, port or path. A refused host fails with `is not an allowed registry host`.

Helm repository URLs can't have a query string or fragment, since the console adds `/index.yaml` to them. OCI URLs and the chart download links within an index aren't affected.

These checks don't replace network policies, which also cover DNS records that change between the check and the connection.
