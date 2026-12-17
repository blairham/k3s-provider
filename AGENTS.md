# AGENTS.md: k3s-provider

Guidance for AI coding agents working in this repo. `CLAUDE.md` imports it.

## Project overview

chaos-lab's provider for its `container` run mode: Kubernetes in one container. chaos-lab starts the
binary through HashiCorp go-plugin (gRPC) and calls Info, Provision and Teardown; for each run the
provider starts k3s in docker through testcontainers-go, applies the manifests its options name,
and answers with an `EnvironmentDescriptor`. Module `github.com/blairham/k3s-provider`, Go 1.27.

## Quick reference

| | |
| --- | --- |
| `make build` | `build/k3s-provider` |
| `make install` | `go install` it, where chaos-lab finds it on PATH |
| `make test` | `go test -race ./...` (no docker) |
| `make e2e` | chaos-lab's HardKillRecovery in container mode, twice, nothing to nothing (docker, about a minute) |
| `make docs` | regenerate `docs/cli.md` |

## Structure

- `cmd/k3s-provider/`: `main`, one line: `command.Main`.
- `command/`: Nomad-style CLI (hashicorp/cli + go-flags + lipgloss): `list`, `teardown`, `version`,
  and `Main`, which serves the plugin when chaos-lab's handshake cookie is set and runs the CLI
  otherwise.
- `internal/provider/`: the contract's calls, options, and per-run records.
- `internal/k3s/`: the docker side: the run's network and k3s container (testcontainers-go), their
  removal by label, and finding the daemon from the docker CLI's current context.
- `internal/kubeconfig/`: the run's own kubeconfig, and adding and removing its context in the
  user's.
- `internal/kube/`: inside the cluster: wait for the API and a Ready node, the run's namespace,
  server-side apply, and waiting for workloads.
- `e2e/`: the end-to-end test, built only with `-tags e2e`.

## Design decisions

- **One container per run, named and labeled after the run id.** Container and network are
  `k3s-provider-<run id>`, and carry `io.github.blairham.k3s-provider.run=<run id>`. Teardown gets
  only the run id and removes by that label, so it is idempotent and safe after a failed or zero
  provision. Container removal takes its anonymous volumes with it.
- **A dedicated network with a fixed IP, and a fixed host port.** On the default bridge a restarted
  k3s container can come back with a new IP, and the server then exits after `NodeIPs changed`.
  Each run gets a bridge network on a free `/24` of `10.213.0.0/16` (the first tried is picked from
  the run id) with the container at `.2`, and the API server on a free port of `127.0.0.1`.
- **testcontainers' reaper is on by default.** Everything carries the testcontainers session label,
  so a provider that dies without a Teardown still leaves nothing in docker (shown by SIGKILLing
  chaos-lab and the provider mid-run). The reaper cannot edit the kubeconfig; `k3s-provider list`
  and `teardown <run id>` clean up after such a crash. chaos-lab `-keep` needs
  `-provider-opt reaper=false`, or the reaper removes the kept cluster when the provider exits.
- **The docker daemon is the docker CLI's.** testcontainers reads `DOCKER_HOST` and its own
  properties file but not the CLI's current context (colima, OrbStack, Rancher Desktop). When
  neither is set, the provider sets `DOCKER_HOST` from the current context, and on macOS the reaper's
  socket override to `/var/run/docker.sock`, the socket inside those daemons' VMs.
- **The user's kubeconfig gets the context; the current context never changes.** Merged through
  client-go's `ModifyConfig` (kubectl's lock, per-entry writes), so concurrent edits by other tools
  survive. A name that already exists is refused. Teardown removes the three entries from the file
  the run record says they went into, and clears the current context only if it was the run's. The
  descriptor names the run's own kubeconfig (`$XDG_STATE_HOME/k3s-provider/runs/<run id>.kubeconfig`).
- **Options are strict.** Unknown keys, and per-component keys for a component no `component.<name>`
  declared, are errors. Environment files and a declared `RigSpec` are refused with Unimplemented
  until the provider can deploy them.
- **No add-ons yet.** No Chaos Mesh, so chaos-lab's hard kill is a grace-0 delete, which only works
  on pods with a controller; no Prometheus, so scenarios needing container usage are skipped.

## Conventions

- Go, gofumpt, golangci-lint v2 via the pre-commit hook (never by hand); SPDX header on every
  `.go` file. American English, no em dashes in prose.
- chaos-lab is required at a released tag (`go get github.com/blairham/chaos-lab@vX.Y.Z`). Never
  add a local `replace`: CI cannot resolve it.
- The k3s image is pinned by tag and digest (`k3s.Image`); Renovate moves it.
- The baseline's synced files (`.golangci.yml`, `.pre-commit-config.yaml`, `.gitleaks.toml`,
  `.yamllint.yml`, `.editorconfig`, `.github/renovate.json5`, `.github/CODEOWNERS`, the Scorecard and
  CodeQL workflows) are rendered by `blairham/.github`'s `make sync REPO=k3s-provider`; never
  hand-edit them. It is listed in `repos.yml` there, so the weekly drift check covers it.

## CI/CD

- `ci.yml` calls `blairham/.github`'s `go-ci.yml` (Pre-commit, Build and test on Ubuntu and macOS,
  Fuzz); its checks report as `CI / <job>`.
- `e2e.yml` runs `make e2e` on an amd64 runner for every pull request, every push to `main` and
  weekly, with the chaos-lab version `go.mod` requires. It fails if the test skipped.
- `pr-title.yml` requires a Conventional Commit title: it is the changelog entry and the bump.
- Releases are release-please's (`release-please.yml`): merging its `chore(main): release X.Y.Z`
  pull request tags and calls `release.yml`, which runs `go-release.yml`: archives, a signed
  `checksums.txt`, provenance, and the bottled Homebrew formula in `blairham/homebrew-tap`
  (`homebrew_bottles:`, from the `blairham/goreleaser` fork). The first release is `v0.0.0`. No image.
- The repository needs the same settings as kind-compose-provider: the `RELEASE_APP_CLIENT_ID`
  variable, the `RELEASE_APP_PRIVATE_KEY` and `HOMEBREW_TAP_TOKEN` secrets, private vulnerability
  reporting, and a `main` ruleset requiring the CI, CodeQL and PR title checks.

## Testing

- Unit tests fake docker (a `Docker` interface) and the cluster (a `Kube` interface, and client-go's
  fake clientset), and point `KUBECONFIG`, `HOME` and `XDG_STATE_HOME` at `t.TempDir()`. They need
  no docker.
- `make e2e` is the evidence that matters: it runs chaos-lab's `HardKillRecovery` in `-mode
  container` against `e2e/testdata/web.yaml` (two nginx replicas) twice, with a sandboxed
  kubeconfig and state dir, and fails if a run did not PASS or left a labeled container or network,
  a new dangling volume, a kubeconfig entry, a changed current context, or provider state.
