## Broad elixir style guidance

1. Never use the standard elixir formatter, we don't use it by choice in this codebase as the default styling is goofy.
2. Prefer function head matching to internal case/cond clauses.
3. Never use a nested case when a with expression is possible.
4. Defer to ecto for input validation.  You should rarely need to use put_change, trust the builtins.
5. Avoid usage of `if` and `cond` if a more elegant case expression is possible.
6. There should never be queries outside of schema modules.
7. Use Absinthe dataloaders for batched GraphQL fields, not `batch/3`.
8. Don't add cron jobs (or database-polling timers, or frontend `pollInterval`s) without scrutiny: they are standing load on the central database. Prefer computing on read, reacting to the event that changes the state, or pushing the work to the agent/operator/gateway in the cluster. See `.cursor/skills/console-cron-jobs/SKILL.md`, and justify any new or more frequent job in the PR description.

## Broad go guidance

The repo has a substantial amount of go code, all in a go workspace under `go/`.  Here are some broad rules for interactin with it:

* You must always format all go code, linters will validate.
* You should prefer using code generators in the Makefiles associated with whatever module you're interacting with. Never manually edit generated files, it'll be overwritten.

## Broad frontend guidance

Reusable UI belongs in `js/design-system` (`@pluralsh/design-system`), not `js/console`.

* Buttons, inputs, tables, chips, empty states, icons, and other product-agnostic primitives go in the design system and are exported from `@pluralsh/design-system`.
* `js/console` composes those primitives and owns page/feature wiring, GraphQL, and routes.
* Before adding a new component under `js/console`, search the design system and reuse or extend it.
* Exceptions: one-off page layout, GraphQL-coupled views, and console-only feature screens.

## Starting work

Before you create a branch or start changing anything, run `git fetch origin` and branch from the up to date default branch (`origin/master`), not from whatever is checked out locally. A stale base is the usual cause of merge conflicts here, since this repo has a lot of shared, generated and versioned files: migrations (a timestamp that was free locally can already be taken upstream, and Ecto rejects duplicate versions), generated GraphQL schema and Go client code, CRDs and docs, and tests that many changes touch.

* On a branch that already exists, fetch and bring in the default branch before you continue, and again before you push.
* After merging or rebasing, regenerate generated files (`make update-schema`, the Go `make generate`/`make manifests`/`make codegen-crd-docs`, `make sync` in `js/documentation`) instead of resolving them by hand, and re-check that your new migration's version is still the latest and unique.
* Migrations must run on postgres-compatible dbs without plpgsql: no triggers or stored functions. Enforce invariants with plain constraints (checks, composite foreign keys) and in the application, in the same transaction as the write.
* The only reason to skip this is a deliberate one, like stacking on another unmerged branch. Say so in the PR description when you do.

## Federated workload documents

Scoped workload tokens (agent run, stack run and sentinel harnesses, the devbox gateway, KAS) may only run the GraphQL documents in `priv/federation/workload_documents.json`, which `Console.Federation.Documents` compiles in. Operators and their harness images lag the console, so the file keeps every document they have ever sent:

* Changing a Go client document or fragment that one of those workloads uses changes its persisted hash. `make update-schema` runs `mix federation.documents`, which appends the new hash; commit the file with the regenerated client. Never remove entries, or operators still sending them start failing with "token scopes not satisfied".
* Changing a subscription the operator builds (`go/deployment-operator/pkg/websocket`) means adding its new text under `subscriptions` next to the old one. The websocket tests fail until you do.
* Giving a workload a new root field means adding it to that workload's scope under `scopes`, and releasing the console before the operator that sends it.

## Temporary (JIT) kubernetes credentials

Groups named `plrl:jit:*` are bound by operators in kubernetes RBAC on the promise that only an approved temporary credential's jwt (`typ: "jit"`, minted only by `Console.Deployments.TemporaryCredentials` through `Console.Guardian`'s `jit:` option) ever carries one, and only for its `plrl.cluster`. Keep it that way:

* Never add a path that puts group names into a jwt or token response without dropping `Console.Schema.Group.jit_name?/1` ones (see `Console.Guardian`, `Console.JWT.Mcp`, KAS's `WithoutJITGroups`).
* The db refuses members and role bindings for jit groups with plain constraints (a composite fk on `(group_id, group_jit)` to `groups (id, jit)`, see `AddJitGroupConstraints`), and `Console.Services.Users` refuses them first. Don't work around either, skip jit groups when syncing from an identity provider, and don't reach for triggers or plpgsql: the console runs on postgres-compatible dbs without them.
* Which clusters a credential applies to is decided in one place, twice: `TemporaryCredential.matches?/2` (checked at request and again at fetch) and its query form `TemporaryCredential.for_cluster/2`. Every selector a credential sets (project, tags, explicit clusters) narrows the set, and at least one is required, so a credential never silently applies to every cluster. Change both together, and never let a project's deletion leave its credentials unscoped (the fk cascades).
* A fulfilled request's group counts in console rbac too, elevating its requester in memory only, and its jwt (only for a request naming a cluster) in that cluster's kubernetes rbac: `TemporaryCredentials.elevate/1` adds the group of each live fulfilled request (carrying its expiry, which `Console.Schema.Group.live/2` enforces wherever permissions are checked), and only for interactive login sessions (`Console.Guardian.session_claims/0`), never access tokens, agents' or scoped jwts. Never turn an elevation into a db membership, never let a jit group count toward requesting or approving a credential, and never let one reach a role binding (the db refuses it) or a token leaving the console (Hydra, MCP).
* Workbench jobs run elevated only via `workbench_jobs.elevation_id`, set when the elevated user opts in at creation and dropped when someone else follows up; `Clusters.control_plane/3` mints a jit jwt only for the elevation's own cluster.
* `jit` and `sudo` jwts are never console logins (`Console.Guardian.resource_from_claims/1`). New mutations that should need a fresh re-login use the `SudoRequired` middleware (`Console.Sudo`), with `:session` if they create lasting access that automation has to create too, which only holds login sessions to it.

## Group names in kubernetes

KAS impersonates a user's group names as is, so one a cluster already binds grants that binding's permissions:

* Names under a prefix kubernetes or a distribution reserves (`system:`, `kubeadm:`, `eks:`...) can't be created, see `Console.Schema.Group.reserved_name?/1`. Login sync skips them instead of failing.
* Names a distribution binds which are too common to refuse (openshift's `cluster-admins` and `dedicated-admins`) are dropped by KAS on that distribution's clusters only, see `WithoutDistroGroups`. It asks the console for the distro, and drops them if that can't be told.

## Pull requests

When opening a pull request (or merge request) with the devbox `create_pull_request` tool, always follow the repo's template. The tool doesn't apply it for you, so read it first and write the body into the template's own sections (headings, test plan, checklist, any trailing metadata lines) rather than a free-form body. Tick only the checklist items that are true, and say what wasn't run. This holds in every repo that has a template, and for each PR when you open several.

Where the template lives depends on the SCM:

* GitHub: `.github/PULL_REQUEST_TEMPLATE.md`, or `PULL_REQUEST_TEMPLATE.md` in the repo root or `docs/`. A `PULL_REQUEST_TEMPLATE/` directory holds several; pick the one that fits.
* GitLab: `.gitlab/merge_request_templates/*.md` (`Default.md` is the default one).
* Azure DevOps: `pull_request_template.md` in `.azuredevops/`, `.vsts/`, `docs/` or the repo root, or a branch-specific one in `.azuredevops/pull_request_template/branches/<branch>.md`.
* Bitbucket: there's no standard template file, so look for one in the repo (`.bitbucket/`, `docs/`, the root) and follow its contributing guide. Bitbucket can also set a default description in the repo's settings, which isn't visible from a checkout. Unverified: if the repo has neither, say so in the PR rather than guessing.

If none of these exist, `git ls-files | grep -iE '(pull|merge)_request_template'` finds a template kept elsewhere. With no template at all, write a plain description: what changed and why, how it was tested, and what wasn't.

In this repo CI also enforces two things the template implies: the body must contain a test environment link matching `https://console.*.onplural.sh` (link the env the change should be verified in, and say if it isn't deployed there yet), and the PR must carry exactly one of the labels `bug-fix`, `enhancement`, `breaking-change`, `dependencies`, `release` or `documentation` (pass it as `labels` to the tool).
