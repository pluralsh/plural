---
title: Management controller
description: GitOps CRDs reconciled on your management cluster
---

The **management controller** runs on your management cluster and reconciles the Plural Management API — the CRDs that register clusters, services, Git repositories, stacks, PR automations, and other control-plane resources with the Console.

It acts as a GitOps frontend to the Console API: you declare desired state in Kubernetes, and the controller creates, updates, and synchronizes the corresponding Console resources. This is the same pattern described in [Management Controllers Reconciliation Logic](/plural-features/continuous-deployment/management-controllers-reconciliation-logic).

## Global configuration

Console-wide settings that are not tied to a single service or cluster — agent fleet Helm defaults, observability backends, AI providers, RBAC bindings, repository references, and more — are configured through the `DeploymentSettings` CRD. See [DeploymentSettings](deployment-settings) for the singleton name, namespace, and full spec reference.

## Secret references and namespaces

The controller reads Kubernetes Secrets with its own permissions, so by default a resource can only reference a Secret **in its own namespace**. This keeps a controller that's shared between teams or namespaces from being used to read another namespace's secrets. An empty `namespace` on a reference means the resource's own namespace.

This applies to the Secret references on:

- `ServiceDeployment`: `spec.helm.valuesFrom` and `spec.configurationRef`
- `GlobalService`, `ManagedNamespace` and `PreviewEnvironmentTemplate`: the template's `configurationRef`
- `ServiceContext`: `spec.secretRef`
- `ObservabilityProvider`: `spec.credentials.datadog` and `spec.credentials.newrelic`

Fields that reference a Secret by name only (for example `InfrastructureStack` files and environment variables, or `DeploymentSettings` credentials) are always read from the resource's own namespace.

Cluster-scoped resources, such as `GitRepository` and `ScmConnection`, have no namespace to be confined to, so their Secret references always name one and aren't restricted. They can only be created by someone with cluster-wide access.

A resource that references a Secret in another namespace isn't synced, and its `Synchronized` condition reports which field and namespace were rejected.

### Allowing cross-namespace references

If you rely on references across namespaces, for example a `ServiceDeployment` reading values from a shared secrets namespace, either move those Secrets into the resource's namespace or turn the restriction off for the controller:

```yaml
# values for the controller chart
controllerManager:
  allowCrossNamespaceSecrets: true
```

This sets the `--allow-cross-namespace-secrets` flag (or `ALLOW_CROSS_NAMESPACE_SECRETS=true`). Only do this on a controller that doesn't serve namespaces you don't trust.

## API reference

The full Management API schema is in the {% doclink to="overview_api_reference" %}Management API Reference{% /doclink %}. Go types live in the [console controller API](https://github.com/pluralsh/plural/tree/master/go/controller/api/v1alpha1).

## Read-only vs write resources

The controller also handles resources created outside Kubernetes. For instance, clusters are often provisioned in Terraform first. The controller can detect an existing Console resource and enter read-only mode — populating `status` for composition with other CRDs without taking ownership of lifecycle or drift.

## Getting started

If you used `plural up`, your management repo already contains bootstrap manifests for the management controller and a `DeploymentSettings` resource at `bootstrap/settings.yaml`. See [The deployment operator](/plural-features/continuous-deployment/deployment-operator) for per-cluster agent configuration on workload clusters.
