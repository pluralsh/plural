<p align="center">
  <a href="https://www.plural.sh">
    <picture>
      <source media="(prefers-color-scheme: dark)" srcset=".github/assets/plural-full-logo-white.svg">
      <img alt="Plural" src=".github/assets/plural-full-logo-black.svg" width="220">
    </picture>
  </a>
</p>

<p align="center">
  <strong>Fleet management for Kubernetes, in your own cloud or ours.</strong>
</p>

<p align="center">
  <a href="https://docs.plural.sh">Docs</a> ·
  <a href="https://www.plural.sh">Website</a> ·
  <a href="https://discord.gg/pluralsh">Discord</a> ·
  <a href="#development">Development</a>
</p>

---

This repository holds Plural's core control plane, its agents and its web frontend. Plural handles:

* **Continuous deployment** across your whole fleet, including pipelines and observers, together with the [deployment operator](go/deployment-operator) running in each cluster
* **Infrastructure as code**, running Terraform, Pulumi and other tools from the same git repositories
* **Pull request automation** for self-service workflows
* **Notifications** to Slack, Teams or email, routed by event or affected resource
* **AI features**, built on information gathered from across your fleet

You can host it anywhere, or let us run it for you with Plural Cloud.

## Contributor Program

We are currently trying to aggregate compatibility and dependency information for many CNCF add-ons within the kubernetes ecosystem.  You can see some early examples in `static/compatibilities` and are hoping to get community support getting these built out and keeping them up-to-date.  We are focused on properly compensating any contributions to the Plural platform, which includes a bounty for either adding the compatibility info for a net-new application, or updating the information alongside a new version that has been released.  Currently the rewards are:

* $50 for adding compatibilities for a specific version of an application
* $150 for adding a new application and all to-date compatibility information
* $300 for a new compatibility scraper (these are all defined in `utils/compatibility/scrapers`)

Awards are limited to one award per contributor per calendar month. This helps keep the program sustainable and ensures reviewers can give submissions appropriate attention.

To be eligible for the upgrade bounty you'll need to submit a PR to this repo with the changes and a link to whatever documentation confirms the correctness of the information.  We'll then review and if it's correct and useful for the broader community, you'll be eligible for the reward once merged.  A quality PR for compatibility tables includes:

1. The table itself at `static/compatibilities`
2. A scraper to automatically generate them in the future at `utils/compatibility/scrapers`
3. A link to the docs in PR description proving the logic in 1-2 is sound
4. Ensure the following are provided (you can use either argo-cd or ingress-nginx as decent examples to imitate):
   a. helm repository url
   b. brand icon (add dark icon if necessary when standard icon is only dark colors)
   c. git repository url
   d. release url

To claim the reward, you should get in touch with us on our discord at https://discord.gg/pluralsh and we'll simply need to confirm that you did the work (easy way to do that is linking your discord handle on the relevant PRs) and we'll give you the bounty you've earned.

## Development

There are three core components in this repo:

* server core - written in elixir, mainly exposing a graphql api
* JavaScript workspace - lives under `/js` and contains the web frontend, design system, and documentation site
* react frontend - lives under `/js/console` and is bundled in the elixir server docker image to make self-hosting simple
* documentation site - lives under `/js/documentation` and shares the frontend Yarn workspace and design system
* `go/*` - a number of golang projects, the main one being `go/controller`, which manages the operator for defining all kubernetes CRDs that control the GitOps experience of using Plural.

### Developing Web
To begin developing the web app, install npm & yarn, then run:

```sh
cd js
corepack enable
yarn install --immutable
yarn workspace console start:cd # or any other yarn target, we often test on different Plural instances
```

Run `make documentation` to start the documentation site.

From `js/`, `yarn lint` and `yarn test` cover every JavaScript workspace. `make js-lint` and `make js-test` do the same from the repository root.

### Developing Server
To make changes to the server codebase, you'll want to install elixir and rust (for nif compilation) on your machine.  For Mac desktops, we do this via mise, which can be done simply at the root of the repo like so:

```sh
brew install mise
mise install
```

Once elixir/rust is available, all server dependencies are managed via docker-compose, and tests can be run via `mix`, like so:

```sh
make testup
mix local.hex
mix deps.get
mix test
```

### Git Hooks
Custom Git hooks are stored in `.githooks` directory. They run staged frontend formatting and ensure that controller or client code generation stays current. In order to enable git hooks for this repo run:

```sh
make install-git-hooks
```

### Troubleshooting
#### Installing Erlang 
If `mise install` fails with `cannot find required auxiliary files: install-sh config.guess config.sub` then run:

```sh
brew install autoconf
autoconf -V
```

(this was more of an issue with asdf but possibly an issue with mise installs of erlang/elixir as well, keeping around for posterity)

You can read more here: https://github.com/asdf-vm/asdf-erlang?tab=readme-ov-file#osx
