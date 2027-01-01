---
title: External secret providers
description: Load the Console's core secrets from AWS Secrets Manager, GCP Secret Manager, Azure Key Vault or HashiCorp Vault
---

# Background

By default the Console reads its core secrets (encryption key, jwt secret, OIDC client, erlang cookie, admin password, database url) from the `console-env` Kubernetes secret that the Helm chart renders out of `secrets.*` values. That means those secrets live in your Helm values, and in whatever repo or tool holds them.

If your organization keeps secrets in a cloud secret manager instead, the Console can fetch them itself at boot from:

- **AWS Secrets Manager** (`aws`)
- **GCP Secret Manager** (`gcp`)
- **Azure Key Vault** (`azure`)
- **HashiCorp Vault** KV v2 (`vault`)

Authentication only uses federated workload identity, so you don't need any static cloud credentials in the cluster.

## How it works

1. You create **one** secret in your provider. Its value is a flat JSON object whose keys are the Console's environment variable names.
2. You opt in through the chart's `secretStore` values.
3. At startup, before anything else is configured, the Console fetches that secret with the provider's SDK. Every key in the secret **takes precedence** over the same variable in the Kubernetes secret. Anything that's missing from the store falls back to the Kubernetes secret as before.
4. If the secret can't be fetched, isn't valid JSON, or isn't a JSON object, the Console **crashes at boot** with an error naming the provider, the secret and the cause. It won't start up half-configured.

The database migration job uses the same lookup, so `ADMIN_PASSWORD` can also come from the store.

When `secretStore.enabled` is `false`, which is the default, nothing changes: the chart renders the same Kubernetes secret as before, and the Console reads from it first.

## Supported keys

| Key | Purpose |
|---|---|
| `AES_KEY` | Encryption key for secrets at rest in the database |
| `JWT_SECRET` | Legacy jwt signing secret, also used to derive `SECRET_KEY_BASE` when that isn't set |
| `SECRET_KEY_BASE` | Signs session cookies and download links (at least 64 characters) |
| `ERLANG_COOKIE` | Distribution cookie for clustering Console replicas |
| `ADMIN_PASSWORD` | Password of the bootstrap admin user, read by the migration job |
| `POSTGRES_URL` | Full database connection url |
| `POSTGRES_PASSWORD` | Database password, when you use discrete db settings instead of `POSTGRES_URL` |
| `OIDC_CLIENT_ID` / `OIDC_CLIENT_SECRET` / `OIDC_CLIENT_PRIVATE_KEY` | Custom OIDC client credentials |
| `OIDC_DISCOVERY_URL` | Custom OIDC discovery document url, required with `OIDC_CLIENT_ID` |
| `OIDC_SCOPES` / `OIDC_CLIENT_KEY_ID` / `OIDC_CLIENT_ASSERTION_AUDIENCE` / `OIDC_AUTH_METHOD` / `OIDC_PKCE_ENABLED` / `OIDC_USERINFO` | Optional custom OIDC settings, so the whole OIDC config can live in the store |
| `PLURAL_CLIENT_ID` / `PLURAL_CLIENT_SECRET` / `PLURAL_DISCOVERY_URL` | Plural OIDC client credentials |

For example:

```json
{
  "AES_KEY": "...",
  "JWT_SECRET": "...",
  "ERLANG_COOKIE": "...",
  "ADMIN_PASSWORD": "...",
  "POSTGRES_URL": "postgresql://console:...@db.internal:5432/console",
  "OIDC_CLIENT_ID": "console",
  "OIDC_CLIENT_SECRET": "...",
  "OIDC_DISCOVERY_URL": "https://idp.example.com/.well-known/openid-configuration"
}
```

## Helm values

```yaml
secretStore:
  enabled: true
  provider: aws        # aws | gcp | azure | vault
  name: plural/console # provider-specific, see below
  # optional, provider-specific
  region: ~     # aws
  project: ~    # gcp
  vaultUrl: ~   # azure
  address: ~    # vault
  role: ~       # vault
  authPath: ~   # vault, defaults to kubernetes
  namespace: ~  # vault enterprise namespace
```

With `secretStore.consolidate: true` (in addition to `secretStore.enabled`), the chart writes the placeholder `__PLRL_SECRET_STORE_PLACEHOLDER__` into the Kubernetes secret for `JWT_SECRET`, `ERLANG_COOKIE`, `AES_KEY` and `ADMIN_PASSWORD` whenever the matching `secrets.*` value is unset. The Console treats the placeholder as unset. This keeps the secret's keys present on existing (legacy) installs, so nothing that mounts or references them breaks, without the real values ever passing through Helm. Without `consolidate` (the default), the Kubernetes secret is unchanged and keeps whatever `secrets.*` values are set, for backwards compatibility.

## Provider setup

The Console uses the pod's service account identity in every case. Annotate it through the chart's `serviceAccount.annotations`.

### AWS Secrets Manager

- `name`: the secret's name or ARN. The secret must be a `SecretString`.
- `region`: optional. Defaults to `AWS_REGION` (injected by IRSA and Pod Identity) or the region in the ARN.
- Identity: IRSA (`eks.amazonaws.com/role-arn` annotation) or EKS Pod Identity, through the same ExAws credential chain the Console already uses for S3 and RDS IAM auth.
- The role needs `secretsmanager:GetSecretValue` on the secret, plus `kms:Decrypt` if the secret uses a customer-managed key.

### GCP Secret Manager

- `name`: `projects/<project>/secrets/<secret>`, optionally with `/versions/<version>`, or a bare secret name together with `project`. The latest version is read when you don't pin one.
- Identity: GKE Workload Identity, through the metadata server. Bind the Kubernetes service account to a Google service account with `iam.gke.io/gcp-service-account`, or grant the Kubernetes principal directly. Outside GKE, point `GOOGLE_APPLICATION_CREDENTIALS` (via the top-level `extraEnv` value and a mounted file) at a workload identity federation `external_account` config with a file-sourced token, and the Console exchanges it through Google STS.
- The identity needs `roles/secretmanager.secretAccessor` on the secret.

### Azure Key Vault

- `name`: the full secret url (`https://<vault>.vault.azure.net/secrets/<name>`), or a bare secret name together with `vaultUrl`.
- Identity: AKS workload identity. Annotate the service account (`serviceAccount.annotations`) with `azure.workload.identity/client-id`. With `provider: azure` the chart labels both the Console pods and the migration job pod with `azure.workload.identity/use: "true"`, so the webhook injects `AZURE_CLIENT_ID`, `AZURE_TENANT_ID` and `AZURE_FEDERATED_TOKEN_FILE` into both.
- The identity needs the `Key Vault Secrets User` role on the vault, or a `get` secret access policy.

### HashiCorp Vault

- `name`: the KV v2 secret path, for example `secret/console`. `libvault` adds the `data/` segment for you.
- `address`: the Vault address. Defaults to `VAULT_ADDR`.
- `role`: the Kubernetes auth role bound to the Console's service account and namespace.
- `authPath`: the auth mount. Defaults to `kubernetes`.
- `namespace`: for Vault Enterprise namespaces.
- The role's policy needs `read` on `<mount>/data/<path>`.

## Migrating an existing install

These steps move a standard install, where secrets live in `secrets.*` (and `console.customOidc.*` or `postgres.dsnSecret`), to a secret store without rotating anything.

1. **Collect the current values** from the running Kubernetes secrets, so the store gets exactly what the Console is using now:

   ```sh
   kubectl get secret console-env -n plrl-console -o json \
     | jq '.data | map_values(@base64d) | {AES_KEY, JWT_SECRET, SECRET_KEY_BASE, ERLANG_COOKIE, OIDC_CLIENT_ID, OIDC_CLIENT_SECRET, OIDC_DISCOVERY_URL, PLURAL_CLIENT_ID, PLURAL_CLIENT_SECRET} | with_entries(select(.value != null))' > console-secrets.json

   kubectl get secret console-migration-env -n plrl-console -o jsonpath='{.data.ADMIN_PASSWORD}' | base64 -d
   kubectl get secret postgres-dsn -n plrl-console -o jsonpath='{.data.dsn}' | base64 -d
   ```

   Add `ADMIN_PASSWORD` and `POSTGRES_URL` to `console-secrets.json` if you want the store to own them too.

2. **Create the secret** in your provider, for example:

   ```sh
   aws secretsmanager create-secret --name plural/console --secret-string file://console-secrets.json
   gcloud secrets create plural-console --data-file=console-secrets.json
   az keyvault secret set --vault-name my-vault --name plural-console --file console-secrets.json
   vault kv put secret/console @console-secrets.json
   ```

   Delete `console-secrets.json` afterwards.

3. **Grant the Console's service account access**, as described under [Provider setup](#provider-setup) for your provider.

4. **Enable the store**, and null out the secrets it now owns:

   ```yaml
   secretStore:
     enabled: true
     provider: aws
     name: plural/console

   secrets:
     jwt: ~
     erlang: ~
     admin_password: ~
     aes_key: ~
   ```

   Keep non-secret values such as `secrets.cluster_name`, `admin_name` and `admin_email` as they are. If you leave a `secrets.*` value set, it stays in the Kubernetes secret as a fallback, but the store's value still wins.

5. **Roll out and verify.** The pods restart because the chart's secret checksum changes. If they crash, `kubectl logs` shows a `failed to load secrets from ...` error with the cause, usually missing permissions or a wrong `name`.

To roll back, set `secretStore.enabled: false` and restore the `secrets.*` values.
