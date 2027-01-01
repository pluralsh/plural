---
title: Link workbenches to flows
description: Let a flow's developers run workbench jobs against their own services
---

## Overview

You can link one or more [workbenches](/plural-features/workbenches) to a flow. Everyone with access to the flow can then start workbench jobs from it, for example to find out why a service is failing or to open a pull request with a fix.

This lets your platform team set up a workbench once, with its tools, skills and policies, and share it with the developers who own each application. Jobs started from a flow are limited to that flow's services when they look up Plural services and their manifests.

## Link a workbench

You need write access to the flow, and read access to each workbench you link.

### In the Console

1. Open the flow and go to the **Workbenches** tab.
2. In the side panel, click **Attach workbench**. If the flow already has workbenches, click the **+** icon instead.
3. Click **Add** next to each workbench you want to link, then **Save**.

To unlink a workbench, open the same dialog and click **Remove**.

### With GitOps

If you manage the flow as a custom resource, list its workbenches in `workbenchAssociations`:

```yaml
apiVersion: deployments.plural.sh/v1alpha1
kind: Flow
metadata:
  name: checkout
spec:
  description: The checkout service
  bindings:
    read:
      - groupName: checkout-developers # can run jobs on the linked workbenches
    write:
      - groupName: platform
  workbenchAssociations:
    - workbenchRef:
        name: app-troubleshooting # a Workbench resource
        namespace: infra
```

Each `workbenchRef` points to a `Workbench` resource on the management cluster. When you set `workbenchAssociations`, manage the links only there: syncing the resource replaces the flow's links with this list, including any you added in the Console.

## Run a job from a flow

1. Open the flow and click **Start workbench job**, or go to its **Workbenches** tab.
2. Choose one of the linked workbenches.
3. Describe the task and submit it. Type `@` to mention a service in the flow, or `/` to use one of the workbench's skills.

The **Workbenches** tab also lists the jobs started from the flow, so your team can see what has already been investigated. See [Running workbench jobs](/plural-features/workbenches/running-jobs) for how to follow a job and read its results.

## Access and scope

* **Access comes from the flow.** Anyone who can read the flow can start and view its jobs on linked workbenches, even if they can't read the workbench itself.
* **Service lookups stay within the flow.** When a job lists or inspects Plural services, or reads their files and manifests, it only gets services that belong to the flow.
* **Tools keep their own access.** The flow doesn't narrow what the workbench's other tools can reach, such as logs, metrics, cloud accounts or ticketing systems.
* **Unlinking removes access.** Once a workbench is unlinked, jobs previously started from the flow can't be opened until it's linked again.

{% callout severity="warning" %}
Before you link a workbench, check that its tools and credentials are suitable for everyone who can read the flow. If they aren't, create a separate workbench with narrower tools for that flow.
{% /callout %}

## Related

* [Creating a flow](/plural-features/flows/create-a-flow)
* [Setting up a workbench](/plural-features/workbenches/configuration)
* [Automating workbench jobs](/plural-features/workbenches/automation)
