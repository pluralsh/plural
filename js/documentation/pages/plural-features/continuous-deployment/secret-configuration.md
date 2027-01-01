---
title: Secret configuration
description: Pass secrets from your management cluster into services and global services
---

Most services need a few values that can't live in Git, like an API key or a database password. Instead of committing them, keep them in a Kubernetes secret on your management cluster and reference it with `configurationRef`. Each key in the secret is then available for templating as `{{ configuration.<key> }}`, in Helm values files and plain Kubernetes YAML.

## How it works

1. You create a Kubernetes secret on the **management cluster**, next to the `ServiceDeployment` or `GlobalService` that uses it.
2. The [management controller](/plural-features/continuous-deployment/management-controller) reads the secret and syncs its keys to the Console as the service's configuration.
3. The deployment operator on the **target cluster** fetches that configuration along with the service, and renders it into any file ending in `.liquid`.

The source secret never has to exist on the target cluster. The controller also watches it, so changing a value updates every service that references it, without a commit.

## Create the secret on your management cluster

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: example-api-secrets
  namespace: infra # same namespace as the resource that references it
stringData:
  apiKey: example-api-key
  dbPassword: example-password
```

Avoid committing this manifest in plain text. Create it with your usual secret-management tooling instead, for example an External Secrets Operator `ExternalSecret`, a sealed secret, or Terraform.

{% callout severity="warning" %}
The secret must be in the same namespace as the `ServiceDeployment` or `GlobalService` that references it. References to other namespaces are rejected by default, see [Secret references and namespaces](/plural-features/continuous-deployment/management-controller#secret-references-and-namespaces).
{% /callout %}

## Reference it from a service

Set `spec.configurationRef` on the `ServiceDeployment`:

```yaml
apiVersion: deployments.plural.sh/v1alpha1
kind: ServiceDeployment
metadata:
  name: example
  namespace: infra
spec:
  namespace: example
  configurationRef:
    name: example-api-secrets # the secret above
    namespace: infra
  configuration: # optional, for values that aren't secret
    logLevel: info
  git:
    folder: helm-values
    ref: main
  repositoryRef:
    kind: GitRepository
    name: infra
    namespace: infra
  helm:
    version: 0.x.x
    chart: example-chart
    url: https://charts.example.com
    valuesFiles:
      - example.yaml.liquid # the .liquid extension enables templating
  clusterRef:
    kind: Cluster
    name: my-cluster
    namespace: infra
```

`configuration` and `configurationRef` are combined into the same `configuration` map, so give their keys different names.

## Reference it from a global service

For a `GlobalService`, `configurationRef` goes inside `spec.template`. The secret still only has to exist once, on the management cluster, and its values are passed to the service on every cluster that matches:

```yaml
apiVersion: deployments.plural.sh/v1alpha1
kind: GlobalService
metadata:
  name: example
  namespace: infra
spec:
  tags:
    fabric: eks
  template:
    namespace: example
    configurationRef:
      name: example-api-secrets
      namespace: infra # same namespace as the GlobalService
    git:
      folder: helm-values
      ref: main
    repositoryRef:
      kind: GitRepository
      name: infra
      namespace: infra
    helm:
      version: 0.x.x
      chart: example-chart
      url: https://charts.example.com
      valuesFiles:
        - example.yaml.liquid
```

For values that differ between clusters but aren't secret, use [cluster metadata](/plural-features/continuous-deployment/global-service#templating-within-global-services) in the same file.

## Use the values in a Helm values file

Both examples above load `helm-values/example.yaml.liquid` from the Git repository:

```yaml
example:
  apiKey: {{ configuration.apiKey | quote }}
  logLevel: {{ configuration.logLevel | default: "info" | quote }}
  database:
    password: {{ configuration.dbPassword | quote }}
```

Only values files ending in `.liquid` are templated. Inline `helm.values` are passed to the chart as they are, so `{{ configuration.apiKey }}` won't be replaced there.

## Use the values in Kubernetes YAML

If your service is a folder of plain manifests, drop the `helm` block, point `git.folder` at that folder, and add the `.liquid` extension to the files you want templated. For example, `manifests/secret.yaml.liquid` creates a secret on the target cluster:

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: example-credentials
type: Opaque
stringData:
  API_KEY: {{ configuration.apiKey | quote }}
  DB_PASSWORD: {{ configuration.dbPassword | quote }}
```

Your workloads can then use it like any other secret, and don't need templating themselves:

```yaml
envFrom:
  - secretRef:
      name: example-credentials
```

Prefer rendering into a `Secret` over a `ConfigMap` or a plain environment variable, where the value is readable by anyone who can view those resources.

## Tips

* **Quote secret values.** Without `quote`, a value containing `:` or `#` can break the YAML, and one like `12345` is parsed as a number. `quote` also handles multi-line values such as certificates and private keys.
* **Check for typos in key names.** A missing key renders as an empty value instead of failing. Use `default` for optional keys.
* **Use `stringData`** when you template a Kubernetes `Secret`. If you need `data`, encode the value with `{{ configuration.apiKey | b64enc }}`.

See [Service templating](/plural-features/continuous-deployment/service-templating) for the other data you can template with, and [Supporting Liquid Filters](/plural-features/continuous-deployment/service-templating/supporting-liquid-filters) for every filter.

## Troubleshooting

If the values don't show up in your service:

1. Check the `Synchronized` condition on the resource in the management cluster. A missing secret, or one in another namespace, is reported there:

   ```sh
   kubectl describe servicedeployment example -n infra
   ```

2. Confirm the file ends in `.liquid`, and for Helm that it's listed in `valuesFiles`.
3. Confirm the key in the template matches the key in the secret exactly, including case.
