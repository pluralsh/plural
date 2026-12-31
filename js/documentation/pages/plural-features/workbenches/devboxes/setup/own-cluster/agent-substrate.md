---
title: Install Agent Substrate
description: Deploy the agent-substrate Helm chart for devboxes, with block homes, a snapshot object store and the microVM sandbox
---

## Overview

Agent Substrate is the sandbox runtime devbox instances run on. The `agent-substrate` Helm chart installs it: an API server, a controller, a node agent (atelet) on the devbox nodes, and a PostgreSQL database for its state. Install it once per cluster, released as `ate` in the `ate-system` namespace.

## The service

Deploy the chart as a Plural service, from `oci://ghcr.io/pluralsh/charts`:

```yaml
apiVersion: deployments.plural.sh/v1alpha1
kind: ServiceDeployment
metadata:
  name: agent-substrate
  namespace: infra
spec:
  name: agent-substrate
  namespace: ate-system
  clusterRef:
    kind: Cluster
    name: <cluster>
    namespace: infra
  repositoryRef:
    kind: GitRepository
    name: infra
    namespace: infra
  git:
    folder: helm
    ref: main
  helm:
    url: oci://ghcr.io/pluralsh/charts
    chart: agent-substrate
    version: "0.1.1"
    release: ate
    valuesFiles:
      - agent-substrate.yaml.liquid
```

Deploy it before the [DevboxRunner](/plural-features/workbenches/devboxes/setup/own-cluster/devbox-runner): until Substrate is up, a runner reports errors instead of registering.

## Values

### Devboxes and state

```yaml
# wires Substrate to the deployment operator's devbox gateway, and makes the
# operator's service account a bootstrap owner, so it can create atespaces
devboxes:
  enabled: true

# Substrate keeps its state in a CloudNativePG cluster in ate-system
cloudnative-pg:
  enabled: true        # set to false if the cluster already runs the CloudNativePG operator

# atelet only needs to run where Substrate workers do: the devbox pool
atelet:
  nodeSelector:
    plural.sh/devbox-pool: devbox
```

atelet doesn't tolerate the `plural.sh/devbox-disk` startup taint, so on a new node it waits for the [node setup](/plural-features/workbenches/devboxes/setup/own-cluster/node-setup) DaemonSet to mount the data disk before it starts. To serve several pools, select on the label's presence instead:

```yaml
atelet:
  affinity:
    nodeAffinity:
      requiredDuringSchedulingIgnoredDuringExecution:
        nodeSelectorTerms:
          - matchExpressions:
              - key: plural.sh/devbox-pool
                operator: Exists
```

### Block homes

Each devbox instance's home is a cloud disk of its own, created from the cluster's disk CSI driver, attached to the instance's VM as a block device, and moved between zones through VolumeSnapshots (see [Home storage](/plural-features/workbenches/devboxes/setup/own-cluster/devbox-runner#home-storage)). Turn on the block driver with the cluster's provisioner:

```yaml
block:
  enabled: true
  # AWS
  provider: ebs.csi.aws.com
  parameters:
    type: gp3
    # an EBS disk created from a snapshot fetches each block from S3 on its
    # first read; a provisioned rate (MiB/s, 100-300) hydrates it at a known speed
    volumeInitializationRate: "300"
  # GCP: provider pd.csi.storage.gke.io, parameters {type: pd-balanced}
  # Azure: provider disk.csi.azure.com, parameters {skuName: Premium_LRS}
```

The operator runs one worker pool per zone of the devbox nodes and keeps each instance in its disk's zone.

### Object store

Substrate keeps instance snapshots in a bucket. `snapshotLocation` takes `s3://bucket/prefix/`, `gs://bucket/prefix/` or `azblob://container/prefix/`.

On AWS, Substrate's API server and atelet reach S3 through EKS Pod Identity associations for the `ate-system/ate-api-server` and `ate-system/atelet` service accounts:

```yaml
objectStore:
  backend: s3
  snapshotLocation: s3://<bucket>/
  s3:
    region: us-east-2
```

On GCP, through Workload Identity, with a separate service account for snapshot transfers:

```yaml
apiServer:
  snapshotTransferServiceAccount: <transfer service account email>
  serviceAccount:
    annotations:
      iam.gke.io/gcp-service-account: <api server service account email>
objectStore:
  backend: gcs
  snapshotLocation: gs://<bucket>/
```

On Azure, through federated identities for atelet (`nodeClientId`) and the API server (`controlClientId`), with the Azure Blob object store plugin:

```yaml
objectStore:
  backend: azureBlob
  snapshotLocation: azblob://snapshots/
  azureBlob:
    accountUrl: https://<account>.blob.core.windows.net/
    containers:
      - snapshots
    tenantId: <tenant id>
    nodeClientId: <atelet identity client id>
    controlClientId: <api server identity client id>
```

### The microVM sandbox

Devboxes run in the `microvm` sandbox class. Install its sandbox configuration and stage its assets (the VM kernel and binaries) into the snapshot bucket:

```yaml
sandboxConfigs:
  microvm:
    enabled: true
assetStaging:
  enabled: true
```

The staging job runs as the API server's identity, so that identity needs write access to the bucket. The assets sit beside the snapshots, under `microvm-assets/`.

### Preview gates

Some runner fields use Substrate preview features. The chart turns on the gates devboxes need:

| Runner fields | Preview gate | Turned on |
|---|---|---|
| `spec.bootstrapScript`, `spec.mise`, `spec.repositories` | `GoldenEgressPolicy`: the golden boot reaches the network to clone repositories and install tools | Always |
| `spec.home` (Block homes) | `ExternalVolumes`: the home is a volume of its own | With `block.enabled` |

To add gates of your own, list them in the chart's `previewGates`. Gate names must match exactly: Substrate doesn't start with a gate it doesn't know. With `GoldenEgressPolicy` off (an older chart, say), a runner that sets any of its fields gets no new revision: its `TemplateReady` condition reports `actor_template.golden_egress_policy: Forbidden`, and instances keep using the previous revision.

See the chart's [values.yaml](https://github.com/pluralsh/plural/blob/master/charts/agent-substrate/values.yaml) for every setting.

## Next step

With the [node pool](/plural-features/workbenches/devboxes/setup/own-cluster), [node setup](/plural-features/workbenches/devboxes/setup/own-cluster/node-setup), Agent Substrate and a [DevboxRunner](/plural-features/workbenches/devboxes/setup/own-cluster/devbox-runner) in place, the runner registers in Plural Console as a devbox under **Settings → AI → Devboxes**. Attach it to a workbench so its members and coding agents can start instances: edit the workbench, open the **Coding agent** step, then the **Devboxes** tab, click **Attach devbox** and save. See [Attaching a devbox to a workbench](/plural-features/workbenches/devboxes#attaching-a-devbox-to-a-workbench) for the access it needs.
