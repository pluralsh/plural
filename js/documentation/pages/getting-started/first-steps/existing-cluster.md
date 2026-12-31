---
title: Bring your own K8s cluster
description: Bootstrap Plural on an existing cluster
---

## Overview

If you want to use only our CD capabilities and keep full control of your Kubernetes setup, you can install a simplified version of Plural onto an existing Kubernetes cluster. We've made this a turnkey process, but there are some prerequisites, namely:

- You'll need to create a Postgres database for state storage, and have a JDBC connection string for it ready of the form: `postgres://<user>:<password>@<host>:5432/<db>`
- You'll need to have your network setup in place so that all clusters you want to deploy to can make outbound network connections to the ingress you configure for Plural CD. In general, this means setting up:

* an ingress controller serving the `nginx` ingress class, which the chart uses by default. `plural up` installs Traefik with its ingress-nginx compatible provider for this, but ingress-nginx works too
* cert-manager - the chart assumes cert-manager handles cert generation by default, but this can be disabled if you use a load-balancer-bound cloud cert manager
* externaldns - to bind DNS entries to the hosts defined in the console's ingress

You are free to customize these at your own risk; usually it's not that challenging. The most likely potential gotcha is ensuring the connection stickiness configuration handles a migration to a different ingress controller. If you're moving an existing `plural up` install from ingress-nginx to Traefik, follow [Migrating from ingress-nginx to Traefik](/getting-started/advanced-config/ingress-migration).

{% callout severity="info" %}
If you're unfamiliar with how to set up these components for your cloud, we have several useful example Terraform setups at https://github.com/pluralsh/bootstrap/tree/main/existing.

They will walk you through effectively everything needed below
{% /callout %}


## Bootstrapping

Make sure your kubeconfig is pointing to the management cluster you want to deploy to, then run the following:

```sh
plural login
plural cd control-plane
```

If you haven't already installed the Plural CLI, we have a Homebrew installation available here:

```sh
brew install pluralsh/plural/plural
```

If you don't have Homebrew, there are more advanced installation instructions [here](/getting-started/first-steps/cli-quickstart).

This will do a few things:

- ask you for basic configuration like FQDNs for your CD install and the Postgres JDBC URL
- set up an OIDC provider for your cluster to provide secure user login
- print a full Helm values file that will be used to install your instance.

You'll then want to run the Helm command we provide. You can inspect the values we've generated first and add some last-mile configuration here, such as swapping out the ingress class or cert-manager issuer (we use `nginx` by default and an issuer of `letsencrypt-prod`).

Then run the generated Helm commands, which should look something like:

```sh
helm repo add plrl-console https://pluralsh.github.io/console
helm upgrade --install --create-namespace -f values.secret.yaml console plrl-console/console -n plrl-console
```

We also strongly recommend you find a secure place to store the generated `values.secret.yaml` file in case you want to manually manage future console updates. You can use tooling like `git-crypt` or `kops` to secure this in git, or save it in a secret manager.

## Manage Console Via CRD

You can also define a CRD to manage your console's upgrade lifecycle at your own pace. This is a two-step process:

1. Create a secret with your current values file, something like:

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: console-values
  namespace: plrl-console
stringData:
  values.yaml: <your values file>
```

This should be done out of band of git as the values contain sensitive information. You can also create it with a single command:

```sh
kubectl create secret generic console-values --from-file=values.yaml=values.secret.yaml -n infra
```

(you'll want to run this in the same directory as your `values.secret.yaml` file, otherwise specify its relative path in the `--from-file` flag)

2. Create a Helm service referencing it in a folder currently being synced via GitOps:

```yaml
---
apiVersion: deployments.plural.sh/v1alpha1
kind: Cluster
metadata:
  name: mgmt # you'd have likely defined this cluster CRD already, but provided here for completeness
  namespace: infra
spec:
  handle: mgmt
---
apiVersion: deployments.plural.sh/v1alpha1
kind: ServiceDeployment
metadata:
  name: console
  namespace: infra
spec:
  namespace: plrl-console # this namespace must be correct
  name: console
  helm:
    version: 0.x.x # VERSION (will be used below, 0.x.x means we float minor and patch versions)
    chart: console
    url: https://pluralsh.github.io/console
    valuesFrom:
      namespace: infra
      name: console-values # maps to the secret we created above
  clusterRef:
    kind: Cluster
    name: mgmt # must be set to your management cluster
    namespace: infra
```

You can then add additional values configuration using the `values` field of a Helm service, or convert it to a multi-source service and source values files directly from git.

## Generate Console Update PRs instead of floating versions

If you want to pin your console version and generate PRs instead of auto-updating, you can use the following Plural CRs to automate that entirely:

```yaml
apiVersion: deployments.plural.sh/v1alpha1
kind: PrAutomation
metadata:
  name: console-upgrader
spec:
  name: console-upgrader
  documentation: Updates the console service to a new helm version
  updates:
    regexReplacements:
    - regex: "version: (.*) # VERSION" # the VERSION comment is simply to assist regex replacement here
      file: bootstrap/console.yaml # rewrite to whatever the actual version of your console is
      replacement: "version: {{ context.version }} # VERSION"
  scmConnectionRef:
    name: workspaces
  title: "Update Plural Console helm chart to {{ context.version }}"
  message: |
    Update Plural Console helm chart to {{ context.version }}

    Release notes available here: https://github.com/pluralsh/plural/releases
  identifier: ${YOUR_REPO_SLUG} # eg pluralsh/plrl-infra
  configuration:
  - name: version
    type: STRING
    documentation: version of the new helm chart
---
apiVersion: deployments.plural.sh/v1alpha1
kind: Observer
metadata:
  name: console
spec:
  crontab: "*/5 * * * *"
  initial: '0.3.81' # or whatever your current chart version is
  target:
    order: SEMVER
    type: HELM
    helm:
      url: https://pluralsh.github.io/console
      chart: console
  actions:
  - type: PR
    configuration:
      pr:
        prAutomationRef:
          name: console-upgrader # references the PrAutomation CR we created above
          namespace: infra
        context:
          version: $value
```