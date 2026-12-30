# Plural Console

Sets up an installation of the Plural Console directly into a Kubernetes cluster. The console serves as a combination of a Kubernetes dashboard, continuous deployment system and general Kubernetes fleet manager.  We recommend using this chart if you'd rather control your management cluster fully, otherwise set up the management cluster using Plural itself and also benefit from self-service open source installation alongside.

## Helm Repository Info

To add the repository, simply run:

```sh
helm repo add plrl-console https://pluralsh.github.io/console
helm repo update
```

We recommend you use the `plural` cli to initialize the basic values, which you can install using the instructions [here](https://docs.plural.sh/getting-started/quickstart#install-plural-cli) or directly from the releases page in our [github repo](https://github.com/pluralsh/plural-cli/) for the cli.  Then you can run:

```sh
plural login
plural cd control-plane
```

to generate your values file and install from there.

## Local OpenAI-compatible embeddings

The optional local embedding server packages the public
`nomic-ai/nomic-embed-text-v1.5` model and exposes TEI's OpenAI-compatible
endpoint. Enable it explicitly:

```yaml
ai:
  localEmbeddings:
    enabled: true
```

The service is available to in-namespace Console and AI proxy pods at:

```text
http://console-embedding-server:80/v1
```

Configure the existing Console deployment settings separately; enabling this
chart value does not select the embedding provider or write database-backed
settings:

```text
embedding_provider: openai_compatible
openai_compatible.base_url: http://console-embedding-server:80/v1
openai_compatible.embedding_model: nomic-ai/nomic-embed-text-v1.5
```

The endpoint is expected to return 512-dimensional embeddings. A custom
OpenAI-compatible image can be selected with
`ai.localEmbeddings.image.registry`, `ai.localEmbeddings.image.repository`,
and `ai.localEmbeddings.image.tag`; an empty registry uses `global.registry`.
The chart does not validate custom image behavior. The default image tag is
independent of the Console chart version. The default 8Gi memory limit and
approximately five-minute startup probe budget allow time for the baked model
to load on CPU nodes.

## Client IPs behind proxies

The console reads client ips from `X-Forwarded-For` for its rate limits and audit
logs. The default suits an ingress controller, with or without a load balancer
with private addresses in front of it. For anything else, like a CDN or a Google
Cloud application load balancer, set `console.config.proxyHops` to the number of
entries your proxies append:

```yaml
console:
  config:
    proxyHops: 2
```

See the [network configuration docs](https://docs.plural.sh/getting-started/advanced-config/network-configuration#client-ips-behind-proxies)
for the value to use in common setups.

## Private Helm and OCI registries

By default the console can use registries on any private address. To limit which
private hosts it may call for them, list them in `console.config.privateRegistries`,
as exact hosts or as suffixes with a leading dot:

```yaml
console:
  config:
    privateRegistries:
      - charts.internal.example.com
      - .svc.cluster.local
```

See the [network configuration docs](https://docs.plural.sh/getting-started/advanced-config/network-configuration#private-helm-and-oci-registries)
for what's allowed with and without it.

## Workbench filesystem

Workbenches get a persistent filesystem backed by
[PseudoFS](https://github.com/pluralsh/telemetry), a single-replica gRPC server
that stores files in the same object store configured in
`console.config.objectStore`. It is installed automatically when an S3 bucket,
GCS bucket, or Azure storage account is configured there, and can be disabled with
`pseudofs.enabled: false`. Each workbench is a separate tenant, and the Console
connects to the in-namespace `console-pseudofs` service.

Agents see a workbench's filesystem at `/workbench` in their Python sandbox,
and users can browse, upload, edit and download its files through the
workbench GraphQL API. Files attached to workbench, queued and agent run prompts
are uploaded to `/_plrl_/uploads/<attachment-id>/<filename>` in the workbench's
filesystem; the `_plrl_` prefix is reserved for files Plural manages.

Data is stored beneath `<console.config.objectStore.path>/fs` (the path
defaults to `plrl`, and the `fs` suffix is `pseudofs.objectStore.subpath`):

```text
s3://<bucket>/<path>/fs/metastore/  SlateDB metastore
s3://<bucket>/<path>/fs/blobs/      file content blobs
```

Set `console.config.objectStore.provider` to `s3`, `gcs`, or `azure` to choose
the backend explicitly. Leave it empty to keep the historical inference, which
prefers an S3 bucket, then an Azure storage account, then a GCS bucket. When
the provider is set, only that backend's settings are passed to the Console.

The StatefulSet runs as the `console` service account, so workload identity
annotations under `serviceAccount.annotations` (IRSA, EKS Pod Identity, Azure
workload identity, or a GKE service account annotation) also grant it bucket
access. When static keys are set in `console.config.objectStore.s3` or
`console.config.objectStore.azure`, they are copied into a
`console-pseudofs-env` secret. A GCS service account JSON key in
`console.config.objectStore.gcs.credentials` is mounted at
`/var/run/gcs/credentials.json` and exposed as `GOOGLE_APPLICATION_CREDENTIALS`.
Other credentials can be supplied with `pseudofs.extraEnv` or
`pseudofs.extraEnvFrom`. The pod inherits the Console's `podLabels` (eg
`azure.workload.identity/use: "true"`), and `pseudofs.podLabels` adds more.

On Azure, leaving `console.config.objectStore.azure.accessKey` unset makes both
the Console and PseudoFS authenticate with workload identity. The identity needs
`Storage Blob Data Contributor` on the container (or account), which also lets
the Console issue the user delegation SAS urls it hands out for downloads.

On GCS, leaving `console.config.objectStore.gcs.credentials` unset does the
same with GKE workload identity. The identity needs object create and delete on
the bucket (`roles/storage.objectAdmin` covers both) and
`roles/iam.serviceAccountTokenCreator` on itself so the Console can sign
download urls.

S3-compatible endpoints reuse `console.config.objectStore.s3.endpoint`; an
`http://` endpoint enables plaintext connections, and
`pseudofs.objectStore.s3.virtualHostedStyle` switches from path-style requests.
The metastore WAL and blobs awaiting upload live on the
`pseudofs.persistence` volume, so keep it enabled for durable writes. Further
tuning maps directly onto the PseudoFS configuration through
`pseudofs.config.filesystem` and `pseudofs.config.search`.

### Bumping PseudoFS

A pinned release of `ghcr.io/pluralsh/pseudofs` (published by the telemetry
repo) is vendored as `pluralsh/fs` under the same tags as the Console image, so
`<global.registry>/fs` defaults to `image.tag`, then the chart `appVersion`. A
custom `global.registry` must also mirror `fs`. To bump it:

1. Pick a published telemetry release and set `PSEUDOFS_VERSION` in
   `.github/workflows/pseudofs-vendor.yaml` to its version, without a leading `v`.
2. Check the release's chart (`chart/pseudofs` in the telemetry repo) for new or
   renamed `config.filesystem` fields and mirror them under `pseudofs.config`.
3. If `proto/pseudofs.proto` changed upstream, copy it into this repo's
   `proto/` directory and run `make proto` to regenerate the Elixir client.
4. Bump the `pseudofs` image in `docker-compose.yml` to the same tag so the live tests (`PSEUDOFS_TEST_ADDR=localhost:9093 mix test
   --only pseudofs` after `make testup`) exercise the new release.

`.github/workflows/pseudofs-vendor.yaml` uses `skopeo copy --all` to copy the
pinned release to `ghcr.io/pluralsh/fs`, `gcr.io/pluralsh/fs` and
`docker.io/pluralsh/fs`, tagged with the same `docker/metadata-action` rules as
the Console image. CI (`test.yaml`) runs it on every pull request and master
push, which produces `sha-<sha>` and `pr-<n>`/`<branch>` tags. Releases
(`publish.yaml`) produce `<version>` tags.

## Values

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| ai.localEmbeddings.affinity | object | `{}` | Pod affinity rules for the local embedding server. |
| ai.localEmbeddings.containerSecurityContext | object | See `values.yaml` | Container security context for the local embedding server. |
| ai.localEmbeddings.enabled | bool | `false` | Deploy the local OpenAI-compatible embedding server. |
| ai.localEmbeddings.extraArgs | list | `[]` | Additional TEI arguments. |
| ai.localEmbeddings.image.pullPolicy | string | `"IfNotPresent"` | Image pull policy. |
| ai.localEmbeddings.image.registry | string | `""` | Image registry; defaults to `global.registry`. |
| ai.localEmbeddings.image.repository | string | `"embedding-server"` | Embedding server image repository. |
| ai.localEmbeddings.image.tag | string | `"v0.1.0"` | Embedding server image tag. |
| ai.localEmbeddings.livenessProbe | object | See `values.yaml` | TEI liveness probe. |
| ai.localEmbeddings.nodeSelector | object | `{}` | Nodes on which to schedule the local embedding server. |
| ai.localEmbeddings.podAnnotations | object | `{}` | Pod annotations for the local embedding server. |
| ai.localEmbeddings.podLabels | object | `{}` | Pod labels for the local embedding server. |
| ai.localEmbeddings.podSecurityContext | object | `{}` | Pod security context for the local embedding server. |
| ai.localEmbeddings.readinessProbe | object | See `values.yaml` | TEI readiness probe. |
| ai.localEmbeddings.resources.limits.cpu | string | `"4"` | CPU limit. |
| ai.localEmbeddings.resources.limits.memory | string | `"8Gi"` | Memory limit. |
| ai.localEmbeddings.resources.requests.cpu | string | `"2"` | CPU request. |
| ai.localEmbeddings.resources.requests.memory | string | `"4Gi"` | Memory request. |
| ai.localEmbeddings.service.port | int | `80` | OpenAI-compatible service and container port. |
| ai.localEmbeddings.servedModelName | string | `"nomic-ai/nomic-embed-text-v1.5"` | Model name accepted by the embedding endpoint. |
| ai.localEmbeddings.startupProbe | object | See `values.yaml` | TEI startup probe used while loading the baked model. |
| ai.localEmbeddings.tolerations | list | `[]` | Pod tolerations for the local embedding server. |
| affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[0].podAffinityTerm.labelSelector.matchExpressions[0].key | string | `"app.kubernetes.io/name"` |  |
| affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[0].podAffinityTerm.labelSelector.matchExpressions[0].operator | string | `"In"` |  |
| affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[0].podAffinityTerm.labelSelector.matchExpressions[0].values[0] | string | `"console"` |  |
| affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[0].podAffinityTerm.topologyKey | string | `"kubernetes.io/hostname"` |  |
| affinity.podAntiAffinity.preferredDuringSchedulingIgnoredDuringExecution[0].weight | int | `100` |  |
| cliContainer.enabled | bool | `false` |  |
| cliContainer.image.repository | string | `"ghcr.io/pluralsh/plural-cli"` |  |
| cliContainer.image.tag | string | `"latest"` |  |
| dbPasswordSecret | string | `"console.plural-console.credentials.postgresql.acid.zalan.do"` |  |
| extraSecretEnv | list | `[]` |  |
| fullnameOverride | string | `""` |  |
| homeDir | string | `"/root"` |  |
| image.imagePullPolicy | string | `"IfNotPresent"` |  |
| image.repository | string | `"dkr.plural.sh/console/console"` |  |
| image.tag | string | `nil` |  |
| imagePullSecrets | list | `[]` |  |
| ingress.annotations."cert-manager.io/cluster-issuer" | string | `"letsencrypt-prod"` |  |
| ingress.annotations."kubernetes.io/tls-acme" | string | `"true"` |  |
| ingress.annotations."nginx.ingress.kubernetes.io/affinity" | string | `"cookie"` |  |
| ingress.annotations."nginx.ingress.kubernetes.io/force-ssl-redirect" | string | `"true"` |  |
| ingress.annotations."nginx.ingress.kubernetes.io/proxy-read-timeout" | string | `"3600"` |  |
| ingress.annotations."nginx.ingress.kubernetes.io/proxy-send-timeout" | string | `"3600"` |  |
| ingress.annotations."nginx.ingress.kubernetes.io/session-cookie-path" | string | `"/socket"` |  |
| ingress.enabled | bool | `true` |  |
| ingress.ingressClass | string | `"nginx"` |  |
| initContainer.image.repository | string | `"gcr.io/pluralsh/library/busybox"` |  |
| initContainer.image.tag | string | `"1.35.0"` |  |
| livenessProbe.failureThreshold | int | `3` |  |
| livenessProbe.httpGet.path | string | `"/health"` |  |
| livenessProbe.httpGet.port | string | `"http"` |  |
| livenessProbe.initialDelaySeconds | int | `15` |  |
| livenessProbe.periodSeconds | int | `10` |  |
| livenessProbe.successThreshold | int | `1` |  |
| livenessProbe.timeoutSeconds | int | `1` |  |
| monitoring.enabled | bool | `false` |  |
| nameOverride | string | `""` |  |
| nodeSelector | object | `{}` |  |
| postgres.dsnKey | string | `"dsn"` |  |
| postgres.dsnSecret | string | `"postgres-dsn"` |  |
| postgres.host | string | `"CHANGEME"` |  |
| postgres.passwordSecret | string | `"postgres-password"` |  |
| postgres.port | int | `5432` |  |
| provider | string | `"custom"` |  |
| readinessProbe.failureThreshold | int | `3` |  |
| readinessProbe.httpGet.path | string | `"/health"` |  |
| readinessProbe.httpGet.port | string | `"http"` |  |
| readinessProbe.initialDelaySeconds | int | `15` |  |
| readinessProbe.periodSeconds | int | `10` |  |
| readinessProbe.successThreshold | int | `1` |  |
| readinessProbe.timeoutSeconds | int | `1` |  |
| replicaCount | int | `2` |  |
| resources.requests.cpu | string | `"100m"` |  |
| resources.requests.memory | string | `"250Mi"` |  |
| service.port | int | `4000` |  |
| service.type | string | `"ClusterIP"` |  |
| serviceAccount.annotations | object | `{}` |  |
| serviceAccount.create | bool | `true` |  |
| shutdownDelay | int | `30` |  |
| tolerations | list | `[]` |  |
