# AGENTS.md: k3s-provider

Guidance for AI coding agents working in this repo. `CLAUDE.md` imports it.

## Project overview

chaos-lab's provider for its `container` run mode: Kubernetes in one container. chaos-lab starts the
binary through HashiCorp go-plugin (gRPC) and calls Info, Provision and Teardown; for each run the
provider starts k3s in docker through the Docker client (`github.com/moby/moby/client`), applies
the manifests its options name or the scenario's compose project, and answers with an `EnvironmentDescriptor`. Module
`github.com/blairham/k3s-provider`, Go 1.27.

## Quick reference

| | |
| --- | --- |
| `make build` | `build/k3s-provider` |
| `make install` | `go install` it, for `chaos-lab dev link` (chaos-lab never looks on PATH) |
| `make test` | `go test -race ./...` (no docker) |
| `make e2e` | seven chaos-lab scenario runs in container mode, nothing to nothing (docker and kind-compose on PATH, about ten minutes) |
| `make docs` | regenerate `docs/cli.md` |

## Structure

- `cmd/k3s-provider/`: `main`, one line: `command.Main`.
- `command/`: Nomad-style CLI (hashicorp/cli + go-flags + lipgloss): `list`, `teardown`, `version`,
  and `Main`, which serves the plugin when chaos-lab's handshake cookie is set and runs the CLI
  otherwise.
- `internal/provider/`: the contract's calls, options, per-run records, and the process's lifecycle
  (`lifecycle.go`: runs it holds, Shutdown for `-keep`, Abandon when chaos-lab dies, Sweep).
- `internal/k3s/`: the docker side: the run's network and attached k3s container, their removal by
  label, listing for the sweep, and finding the daemon from the docker CLI's current context.
- `internal/kubeconfig/`: the run's own kubeconfig, and adding and removing its context in the
  user's.
- `internal/kube/`: inside the cluster: wait for the API and a Ready node, the run's namespace,
  server-side apply, and waiting for workloads.
- `internal/kindaws/`: a run's services as a kind-compose project with one `provider: kind-aws`
  target, its `kind-aws.yml` the services file adopting the run's context (`Target`). Never kind-aws's
  code, and never its CLI. `pin/` holds the
  `kind-compose.yml` and `kind-compose.lock` that pin the kind-aws release it runs; to move it, run
  `kind-compose update` there and commit both. The lock must pin every platform (`TestTheLockPinsEveryPlatform`):
  kind-compose in CI will not add one.
- `internal/kc/`: the kind-compose CLI (`config`, `up`, `describe`). Never kind-compose's code.
- `internal/registry/`: the registry manifest for runs that build images.
- `internal/run/`: runs another CLI, streaming its output.
- `e2e/`: the end-to-end test, built only with `-tags e2e`.
- From kind-compose-provider (`github.com/blairham/kind-compose-provider/pkg/...`, at a released tag):
  `chaosmesh` (the pinned Chaos Mesh install through Helm's Go SDK), `prometheus` (the pinned
  manifest) and `services` (chaos-lab's `redis` and `kafka` endpoints from a kind-aws services config
  and the instance installed from it). One copy for both providers; what differs here is an option.

## Design decisions

- **One container per run, named and labeled after the run id.** Container and network are
  `k3s-provider-<run id>`, and carry `io.github.blairham.k3s-provider.run=<run id>`. Teardown gets
  only the run id and removes by that label, so it is idempotent and safe after a failed or zero
  provision. Container removal takes its anonymous volumes with it.
- **A dedicated network with a fixed IP, and a fixed host port.** On the default bridge a restarted
  k3s container can come back with a new IP, and the server then exits after `NodeIPs changed`.
  Each run gets a bridge network on a free `/24` of `10.213.0.0/16` (the first tried is picked from
  the run id) with the container at `.2`, and the API server on a free port of `127.0.0.1`.
- **The container dies with the provider; no reaper.** The k3s container is created with
  `OpenStdin`, `StdinOnce` and `AutoRemove`; its entrypoint is a `/bin/sh` wrapper (busybox, in the
  image) that keeps k3s as the shell's pid and, from a background subshell holding stdin, sends it
  SIGTERM at end of file. The provider attaches to stdin *before* starting the container and holds
  the hijacked connection, so when the provider exits for any reason, SIGKILL included, the OS
  closes it, the daemon closes the container's stdin, k3s stops (about 2.4s through colima) and
  docker removes the container. Teardown force-removes first and closes the connection after.
- **The provider dies with chaos-lab.** chaos-lab's SDK (v0.6.0 or later) watches the parent pid in
  every plugin. When it changes (re-parented to init/launchd), the SDK cancels the calls in flight,
  waits for them, calls `Provider.Abandon` (`provider.Abandoner`), which tears every held run down as
  chaos-lab would have, and exits, all within 30s. Never add a second parent watch here: the one
  that fires first would cut the other's teardown short.
- **`-keep` needs no option.** chaos-lab arms Teardown before every Provision unless `-keep`, so
  a run still held when go-plugin's `Serve` returns (chaos-lab shut the provider down) is a kept
  run: `Provider.Shutdown` writes `keep` to the wrapper, which stops watching stdin, and marks the
  record `kept`. `k3s-provider teardown <run id>` removes it.
- **The sweep.** Every Provision, `list` and `teardown` tear down runs nobody owns: no running
  container, not kept, and every owning pid (the record's, and the `...k3s-provider.pid` label,
  with `...k3s-provider.host` this host) dead. Unknown owners (pid 0, another host with no record
  here) and running containers are never touched.
- **The docker daemon is the docker CLI's.** `DOCKER_HOST` (with `DOCKER_TLS_VERIFY` and
  `DOCKER_CERT_PATH`) when set, else the endpoint of the CLI's current context (`DOCKER_CONTEXT`,
  else `config.json`'s `currentContext`), else the default socket. Nothing is written to the
  environment.
- **Readiness is the cluster's, not a log line.** Start waits for k3s's kubeconfig to exist and
  parse (failing at once if the container stops); Provision then waits for the API and a Ready
  node.
- **The user's kubeconfig gets the context; the current context never changes.** Merged through
  client-go's `ModifyConfig` (kubectl's lock, per-entry writes), so concurrent edits by other tools
  survive. A name that already exists is refused. Teardown removes the three entries from the file
  the run record says they went into, and clears the current context only if it was the run's. The
  descriptor names the run's own kubeconfig (`$XDG_STATE_HOME/k3s-provider/runs/<run id>.kubeconfig`).
- **Options are strict.** Unknown keys, and per-component keys for a component that neither
  `component.<name>` nor the compose project has, are errors.
- **Compose projects go through kind-compose's CLI** (`internal/provider/compose.go`), as a `context:`
  target on the run's cluster and namespace. The scenario's environment files win, then its `RigSpec`
  (rendered by chaos-lab's `sdk/go/rig`), then the `file` option. A rig's `tls` knob is its component's
  `http_tls`, and its brokers (`rig.Component.KafkaBroker`, sorted, since they come from a map) are
  `endpoints["kafka"]` as `<namespace>/<broker>:9092` when the run's services give none. The project is read with
  `kind-compose config` before the cluster exists, so a bad one is refused early.
- **Built images go through a registry in the run's cluster**, not `ctr images import`: for a
  `context:` target kind-compose builds, pushes and deploys in one `up`, and refuses a built image with
  nowhere to push it. The registry is a pod on the node's network (port 5000), so there is still one
  container per run; docker pushes to a published port of `127.0.0.1` (which docker treats as insecure
  by default), and `registries.yaml`, copied in before k3s starts, mirrors that name to the node's own
  port. It exists only when the project builds. A built `image:` naming a real registry is refused,
  because kind-compose would push it there.
- **There is no `kind-compose down`.** The cluster takes everything in it, which also works after a
  SIGKILL, when `down` could not reach a cluster. What is left outside is kept findable:
  kind-compose's state is in `runs/<run id>.kind-compose` (`KIND_COMPOSE_STATE_DIR`), the images'
  exact names and the registry prefix (which holds the run id) are in the record, and published ports
  use `publish: loadBalancer`, because kind-compose's default forwarder is a detached process.
- **Chaos Mesh in every run's cluster, unless `chaos-mesh=false`.** kind-compose-provider's
  `pkg/chaosmesh` (`chaosMeshOptions`): its pinned chart 2.8.10 (the first whose arm64 chaos-daemon
  ships an arm64 toda) through Helm's Go SDK, in `chaos-mesh`, installed after the API is ready and before the manifests. k3s
  runs containerd at `/run/k3s/containerd/containerd.sock`, not at the chart's default, so
  `chaosDaemon.runtime` is `containerd` and `chaosDaemon.socketPath` points there. One
  controller replica, not the chart's three: the cluster is one node and lives minutes. Helm's cache
  is the provider's own (`$XDG_CACHE_HOME/k3s-provider/helm`). The cluster is the run's, so nothing
  is ever uninstalled. Info promises `chaos-mesh`; chaos-lab's target detects whether it is there.
- **Prometheus in every run's cluster, unless `prometheus=false` or `prometheus-endpoint` names
  another.** kind-compose-provider's `pkg/prometheus` manifest, labeled `managed-by: k3s-provider`
  (server only, cAdvisor every 5s, in memory), applied
  before Chaos Mesh and waited for after it, so the two start together, and until it holds a
  container's CPU: ready is not scraped. The descriptor names it `monitoring/prometheus:web`.
- **The stand-ins are kind-aws's, through kind-compose's kind-aws target, at the release this
  provider pins** (kind-compose's `docs/design-target-providers.md`). `kindaws.Target` writes a project
  in `runs/<run id>.kind-aws` (removed with the record): the pinned lock, an empty compose file, and a
  `provider: kind-aws` target in the run's namespace whose `kind-aws.yml` is the services file plus the
  run's `context:` and `kubeconfig:`, then runs `kind-compose up -d` there with its state beside it.
  kind-compose fetches the signed plugin and verifies it, so no kind-aws is installed. The `kind-aws`
  option names a binary that kind-compose runs instead, as a dev override (`dev.yml`). The install runs
  against the run's own kubeconfig, context and namespace, after the add-ons and before the
  manifests. On k3s kind-aws writes the AWS names to `coredns-custom`, not the Corefile. The endpoints
  come from the instance (its `kind-aws-services` ConfigMap and `kind-aws-ca` Secret), never re-derived.
  The config and the binary are checked before the cluster starts. Nothing is uninstalled.
- **Static keys for the manifests** (`internal/provider/statickeys.go`). k3s has no Pod Identity, so kind-aws
  gives each `podIdentity:` entry static keys in the run's `kind-aws-iam` Secret, named
  `<namespace>.<serviceAccount>.AWS_*`. `kindaws.adopting` sets every entry's namespace to the run's, and
  before applying, the provider adds to each container of a pod template running as an entry's
  `serviceAccountName` (in the run's namespace: `secretKeyRef` reads only the pod's own) the keys from that
  Secret and the run's STS, S3 and region, each only where the container sets none. Only with `s3:` or an RDS
  instance with IAM authentication, the cases where kind-aws makes keys. A compose project's service running
  as an entry's `x-kind-compose.serviceAccount` gets the same through `runs/<run id>.static-keys.yaml`, an
  override layered last that sets `x-kind-compose.secretEnv` (kind-compose v0.9.0). The project is read
  with `kind-compose config` as YAML: its `--format json` leaves out a service's `x-kind-compose`. kind-aws
  (0.11.0 and later) creates the entries' ServiceAccounts in the run's namespace.

## Conventions

- Go, gofumpt, golangci-lint v2 via the pre-commit hook (never by hand); SPDX header on every
  `.go` file. American English, no em dashes in prose.
- chaos-lab and kind-compose-provider are required at released tags (`go get
  github.com/blairham/chaos-lab@vX.Y.Z`, the same for kind-compose-provider). Never add a local
  `replace`: CI cannot resolve it. A fix to Chaos Mesh, Prometheus or the services endpoints is made in
  kind-compose-provider's `pkg/`, released, and taken here with a bump.
- The k3s image is pinned by tag and digest (`k3s.Image`); Renovate moves it.
- The baseline's synced files (`.golangci.yml`, `.pre-commit-config.yaml`, `.gitleaks.toml`,
  `.yamllint.yml`, `.editorconfig`, `.github/renovate.json5`, `.github/CODEOWNERS`, the Scorecard and
  CodeQL workflows) are rendered by `blairham/.github`'s `make sync REPO=k3s-provider`; never
  hand-edit them. It is listed in `repos.yml` there, so the weekly drift check covers it.

## CI/CD

- `ci.yml` calls `blairham/.github`'s `go-ci.yml` (Pre-commit, Build and test on Ubuntu and macOS,
  Fuzz); its checks report as `CI / <job>`.
- `e2e.yml` runs `make e2e` on an amd64 runner for every pull request, every push to `main` and
  weekly, with the chaos-lab version `go.mod` requires and a pinned kind-compose release (kind-aws is the one `internal/kindaws/pin` pins)
  (bumped in the workflow by hand). It fails if the test skipped.
- `pr-title.yml` requires a Conventional Commit title: it is the changelog entry and the bump.
- Releases are release-please's (`release-please.yml`): merging its `chore(main): release X.Y.Z`
  pull request tags and calls `release.yml`, which runs `go-release.yml`: archives, a signed
  `checksums.txt` and provenance. `publish-plugin.yml` then publishes the release as the signed
  chaos-lab plugin `ghcr.io/blairham/chaos-lab/provider/k3s`, which is how users get it; there is no
  Homebrew formula.
  The first release is `v0.0.0`. No image.
- The repository needs the same settings as kind-compose-provider: the `RELEASE_APP_CLIENT_ID`
  variable, the `RELEASE_APP_PRIVATE_KEY` secret, private vulnerability
  reporting, and a `main` ruleset requiring the CI, CodeQL and PR title checks.

## Testing

- Unit tests fake docker (a `Docker` interface) and the cluster (a `Kube` interface, and client-go's
  fake clientset), and point `KUBECONFIG`, `HOME` and `XDG_STATE_HOME` at `t.TempDir()`. They need
  no docker.
- The wrapper is unit-tested with `sleep` in place of k3s (stdin EOF stops it; `keep` does not),
  and each sweep rule has a case that a mutant of it fails.
- `make e2e` is the evidence that matters: it runs chaos-lab's `HardKillRecovery`
  (twice) and `CPUStressStaysReady` against `e2e/testdata/web.yaml` (two nginx replicas),
  `RedisRoundTrip` and `KafkaRoundTrip` against `e2e/testdata/services.yml`,
  `DeclaredEnvironmentRecovery`, and `HardKillRecovery` against `e2e/testdata/built` (an image the run
  builds), with a sandboxed
  kubeconfig, state and cache dir, and fails if a run did not PASS, if the killed pods were replaced
  rather than restarted in place (chaos-lab's evidence that the kill went through Chaos Mesh), or
  left a labeled container or network, an image named after it, a new dangling volume, a kubeconfig entry, a changed current
  context, or provider state.
