# k3s-provider

[![CI](https://github.com/blairham/k3s-provider/actions/workflows/ci.yml/badge.svg)](https://github.com/blairham/k3s-provider/actions/workflows/ci.yml)
[![CodeQL](https://github.com/blairham/k3s-provider/actions/workflows/codeql.yml/badge.svg)](https://github.com/blairham/k3s-provider/actions/workflows/codeql.yml)
[![OpenSSF Scorecard](https://api.securityscorecards.dev/projects/github.com/blairham/k3s-provider/badge)](https://scorecard.dev/viewer/?uri=github.com/blairham/k3s-provider)
[![Go Reference](https://pkg.go.dev/badge/github.com/blairham/k3s-provider.svg)](https://pkg.go.dev/github.com/blairham/k3s-provider)
[![Go version](https://img.shields.io/github/go-mod/go-version/blairham/k3s-provider)](go.mod)
[![License: Apache-2.0](https://img.shields.io/badge/license-Apache--2.0-blue.svg)](LICENSE)

A [chaos-lab](https://github.com/blairham/chaos-lab) provider for its `container` run mode:
Kubernetes in one container. Every run gets its own [k3s](https://k3s.io) cluster in docker, and
nothing is left afterwards, even when chaos-lab or the provider is killed.

## Why

A chaos scenario needs a cluster it can break. Sharing one means runs that fight over ports and
namespaces, and a failed run that leaves its wreckage for the next. Here every run gets a fresh
cluster with Chaos Mesh and Prometheus already in it, and the cluster is gone afterwards: on
teardown, when the provider is killed (even `kill -9`), and when chaos-lab is.

## What works

| | |
|---|---|
| A cluster per run | a pinned `rancher/k3s` in docker on its own network, its context added to your kubeconfig without changing the current one |
| Faults | a pinned Chaos Mesh (chart 2.8.10) for chaos-lab's hard kill, network, IO and stress faults; `chaos-mesh=false` makes a hard kill a pod delete |
| Metrics | a pinned Prometheus scraping container CPU and memory, or another one you name |
| Workloads | Kubernetes manifests (`manifest`), and compose projects through [kind-compose](https://github.com/blairham/kind-compose) (`file`, or the scenario's own), with images built and pushed to a registry inside the run's cluster |
| AWS stand-ins | [kind-aws](https://github.com/blairham/kind-aws)'s RDS, ElastiCache, MSK and S3 at their AWS names (`services`), with static IAM keys handed to your pods |
| Cleanup | teardown by label, a sweep of abandoned runs, `-keep`, and `list` and `teardown` on the command line |

Every option is in [the options reference](docs/reference/options.md).

## Quick start

```sh
make build
chaos-lab run -s HardKillRecovery --set component=web -provider ./build/k3s-provider \
  -provider-opt manifest=e2e/testdata/web.yaml \
  -provider-opt component.web=app=web -provider-opt workload.web=Deployment/web \
  -provider-opt http-port.web=80 -provider-opt ready-path.web=/
# ...
#   > kill evidence: 2 restarted in place, 0 replaced
#   > removed container k3s-provider-chaos-15add32592
# PASS  HardKillRecovery  web recovered from a hard kill within 1m0s
```

It needs a docker daemon and chaos-lab's `HardKillRecovery` scenario in chaos-lab's plugin dir.
[Getting started](docs/getting-started.md) walks through it, with the scenario and the full output.

### Install

chaos-lab installs it. Require it in your project's `chaos-lab.yaml`:

```yaml
requires:
  providers:
    chaos-lab/provider/k3s: "~> 0.1"
```

and chaos-lab fetches the signed build from `ghcr.io/blairham/chaos-lab/provider/k3s`, verifies it
and pins it in `chaos-lab.lock` on first use (`chaos-lab init` does it up front). To run a local build
instead, `chaos-lab dev link chaos-lab/provider/k3s <checkout>`; `make install` puts one in
`$(go env GOPATH)/bin` to link. chaos-lab never looks for a provider on `PATH`.

Then a mode in your config runs it, so `chaos-lab run -s HardKillRecovery --set component=web -mode container`
is enough:

```yaml
modes:
  container:
    provider: k3s
    options:
      manifest: e2e/testdata/web.yaml
      component.web: app=web
      workload.web: Deployment/web
      http-port.web: "80"
      ready-path.web: /
```

Compose projects (a scenario's own environment, or `file`) need kind-compose v0.6.0 or later, and `services`
v0.7.0 or later (`blairham/tap/kind-compose`). `services` needs no kind-aws install: kind-compose fetches the
signed kind-aws plugin this provider's release pins.

## How it runs

chaos-lab starts the binary as a plugin and calls Provision and Teardown. For each run the provider
starts k3s in docker on a network of its own, adds the run's context `k3s-provider-<run id>` to your
kubeconfig, installs Chaos Mesh and Prometheus, creates a namespace named after the run id, installs
the AWS stand-ins, deploys the compose project and applies the manifests, waits for them to be ready,
and hands chaos-lab the context, namespace, component selectors and endpoints. Teardown removes the
container with its volumes, the network, the context and the images built for the run.

A cluster does not outlive its run unless you ask:

- **The provider is killed** (even `kill -9`): k3s runs under a wrapper that stops it when its stdin
  closes, and the provider holds that stdin, so the cluster stops within seconds and docker removes
  it. The rest is swept by the next run, or by `k3s-provider list` or `teardown`.
- **chaos-lab is killed**: the provider sees its parent go and tears the run down, then exits.
- **`chaos-lab -keep`**: the cluster stays up. `k3s-provider list` shows it and
  `k3s-provider teardown <run id>` removes it.

The docker daemon is the one `DOCKER_HOST` names, else the docker CLI's current context (colima,
OrbStack, Rancher Desktop, Docker Desktop). [A run, from nothing back to nothing](docs/architecture/run-lifecycle.md)
has every step.

## Documentation

| | |
|---|---|
| [Getting started](docs/getting-started.md) | the quick start above, step by step |
| [Provider options](docs/reference/options.md) | every option, compose projects, AWS stand-ins, S3 and IAM, Chaos Mesh |
| [Command reference](docs/cli.md) | `list`, `teardown` and `version` |
| [A run, from nothing back to nothing](docs/architecture/run-lifecycle.md) | each step of a run, and what happens when something is killed |
| [Design decisions](AGENTS.md#design-decisions) | why it is built this way |

### Known gaps

- The cluster is one node, with one Chaos Mesh controller replica.
- k3s has no Pod Identity: `podIdentity:` entries become IAM users with static keys, not the EKS
  mechanism, and what the file means on EKS is not read.
- In compose projects, published `ports:` are not forwarded to this machine, bind mounts are refused,
  and a built service whose `image:` names a real registry is refused.
- Chaos Mesh's images are pulled into every run's cluster, which is new each time: about 15s and
  200 MiB per run.
- `make e2e` runs in CI on amd64 only.

## Tests

```sh
make test   # go test -race ./..., no docker
make e2e    # seven chaos-lab runs in container mode, nothing to nothing
```

`make test` needs no docker. With kind-compose on `PATH`, `make e2e` runs chaos-lab's `HardKillRecovery` twice,
`CPUStressStaysReady`, `RedisRoundTrip`, `KafkaRoundTrip`, `DeclaredEnvironmentRecovery`, and
`HardKillRecovery` on an image the run builds, in container mode, each from nothing back to nothing, and fails if a run did not pass, if
its pods were replaced rather than restarted in place (the kill did not go through Chaos Mesh), or
if it left anything behind: a container or network carrying its run id, a new dangling volume, a
kubeconfig entry, a changed current context, or provider state.

## Contributing

Contributions are welcome; read [CONTRIBUTING.md](CONTRIBUTING.md) first. Contributions require a
signed [CLA](CLA.md). This project follows a [Code of Conduct](CODE_OF_CONDUCT.md).

## Security

Report vulnerabilities privately, never in a public issue; see [SECURITY.md](SECURITY.md), which also
lists what the provider can do on your machine (one privileged container per run, one kubeconfig
context).

Releases are signed with cosign; see [Verifying a release](SECURITY.md#verifying-a-release).

## License

[Apache License 2.0](LICENSE). See [NOTICE](NOTICE).
