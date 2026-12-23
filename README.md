# automation-core

This branch holds the CI/release plumbing shared across `prometheus-federator`'s long-lived branches (`main`, `release/v4.x`, `release/v5.x`, `release/v6.x`, `release/v7.x`). It doesn't carry the app source: just the workflow templates, the composite actions they call, and `.golangci.yaml`.

```
automation-core/
├── gero.yaml                        # Which templates gero renders onto the branches
├── templates/                       # The workflow templates
│   ├── ci.yaml.tmpl
│   ├── lint.yaml.tmpl
│   ├── integration.yaml.tmpl
│   ├── prom-fed-e2e-ci.yaml.tmpl
│   ├── release.yaml.tmpl
│   ├── pr-debug-publish.yaml.tmpl
│   ├── push-to-charts.yaml.tmpl
│   └── fossa.yml.tmpl
├── .github/
│   ├── actions/                     # Composite actions the rendered workflows call
│   │   ├── install-yq/
│   │   ├── build-and-push-image/
│   │   └── run-goreleaser/
│   └── workflows/                   # Reusable workflows the branches called before gero, see below
└── .golangci.yaml
```

## Workflows rendered by gero

The workflows of `main` and of each `release/v*` branch are rendered by [gero](https://github.com/rancher/orbs-automation) from `templates/*.tmpl`, as `gero.yaml` lists them. Each is rendered in full: no reusable workflow and no per-branch config. A branch differs only through what gero reads (`goMinor` from its `go.mod`, the k3s versions of its Rancher line's Kubernetes range, the action pins it resolves) and through its own `build.yaml`, where the workflows read `helmVersion`. The repo's own actions are called at `<% automationCore %>`, the commit of this branch the render is made from.

The rendered files start with a header saying they are generated, and `.github/workflows/GERO.md` on each branch records what made them. Don't edit them on the branch: change the template here and render again.

```sh
gero workflows render prometheus-federator release/v7.x                                              # see what a template change does
gero workflows sync                                                                                  # open a PR against each branch whose files would change
```

`release.yaml` and `pr-debug-publish.yaml` attest provenance in the job that builds, on the branch they release from: GitHub's attest actions record which workflow ran them, so they can't run in a workflow called from another repo or branch.

## Actions

- `install-yq`: installs yq if it's missing, checksum-verified against a version pinned in the action. No inputs.
- `build-and-push-image`: buildx setup, registry login, tag/label extraction, build and push. Outputs `digest` and `tags` so whoever calls it can attest right afterwards.
- `run-goreleaser`: checks out the repo, sets up go/yq/kubectl/helm, preps the helm charts (`make package-helm` + `make build-chart`), runs `goreleaser release --clean`.

Whichever workflow calls `build-and-push-image` or `run-goreleaser` has to put the attest step right after it, in the same job, not inside the action.

## Reusable workflows

`.github/workflows/` holds the reusable workflows (`ci.yaml`, `lint.yaml`, `integration.yaml`, `prom-fed-e2e-ci.yaml`, `pr-debug-publish.yaml`) that the branches called before gero rendered their workflows in full. They go once every branch runs its rendered workflows.

## Making changes

- Template changes: edit the `.tmpl`, then run `gero workflows sync` to open a PR on each branch it changes.
- Action changes: edit the action here, then run `gero workflows sync`, so each branch pins the new commit.
