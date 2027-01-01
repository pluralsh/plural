---
title: Flows
description: 'Developer-Facing Portal for your Kubernetes Infrastructure'
---

## Overview

{% callout severity="info" %}
If you want to skip the text and see it in action, jump to the demo video below.
{% /callout %}

Kubernetes is often too overwhelming for developers to comprehend the state of the applications they're managing, even though these are often simple stateless services, static frontends, or small sets of microservices.  Platform engineers often solve this by providing a basic "abstraction layer" on top of their Kubernetes clusters, usually built from a slapdash mix of tools like internal UIs, Backstage, ArgoCD, and others.

Plural Flows provide a first-class way to do this, natively integrated with the rest of the Plural experience.  A Flow encompasses:

* a set of registered Plural Services
* a set of registered Plural Pipelines
* any alerts or pull requests we've discovered attached to those components

It provides several key benefits:

* Better intelligibility for end developers
* Simplified permissions - which propagate to all components of a flow and can be mapped to your AD groups registered with Plural

A flow also gives AI agents a clear boundary for which services belong together and who can work on them. You can [link workbenches to a flow](/plural-features/flows/workbenches), so its developers can troubleshoot and change their own services with an agent your platform team has set up.

# Demo Video

To see all of this in action, watch our live demo video of Plural Flows on YouTube:

{% embed url="https://youtu.be/1OX8OXEilyg" aspectRatio="16 / 9" /%}
