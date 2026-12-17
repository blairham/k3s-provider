# k3s-provider

A [chaos-lab](https://github.com/blairham/chaos-lab) provider for its `container` run mode:
Kubernetes in one container. Every run gets its own [k3s](https://k3s.io) cluster in docker,
started through [testcontainers-go](https://golang.testcontainers.org), and nothing is left
afterwards.

```sh
chaos-lab run -s HardKillRecovery --set component=web -provider k3s \
  -provider-opt manifest=e2e/testdata/web.yaml \
  -provider-opt component.web=app=web -provider-opt workload.web=Deployment/web \
  -provider-opt http-port.web=80 -provider-opt ready-path.web=/
```

or, with a chaos-lab config (`chaos-lab run -s HardKillRecovery --set component=web -mode container`):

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

For each run it:

1. starts a pinned `rancher/k3s` in docker on a network of its own, with a fixed IP on it and the
   API server on a fixed port of `127.0.0.1`, and waits for a Ready node;
2. adds the run's context, `k3s-provider-<run id>`, to your kubeconfig (`$KUBECONFIG`, else
   `~/.kube/config`) **without changing the current context**;
3. creates a namespace named after the run id, server-side applies the manifests you name into it,
   and waits until its Deployments, StatefulSets and DaemonSets are ready;
4. hands chaos-lab the context, the namespace and each component's pod selector;
5. after the run, removes the container with its volumes, the network and the context.

If the provider dies without tearing down, testcontainers' reaper removes the container and the
network. The kubeconfig entry and the provider's run record then stay; `k3s-provider list` shows
such runs and `k3s-provider teardown <run id>` removes them.

## Options (`-provider-opt key=value`)

| Key | |
| --- | --- |
| `manifest` | Kubernetes manifests to apply into the run's namespace (comma-separated paths) |
| `component.<name>` | a component's pod label selector, `key=value[,key=value...]` |
| `workload.<name>` | its controller, `Deployment/<name>` or `StatefulSet/<name>`, for Scale |
| `http-port.<name>`, `ready-path.<name>` | what chaos-lab's HTTP primitives use |
| `container.<name>` | the container for logs and exec |
| `image` | another k3s image (default: the pinned `rancher/k3s`) |
| `reaper` | `false` to turn testcontainers' reaper off; needed with chaos-lab `-keep` |

Unknown keys, and per-component keys for a component without `component.<name>`, are errors.

Not yet: a scenario's own environment files or declared environment (refused, for now), Chaos Mesh
(so a hard kill is a pod delete and needs a controller), and Prometheus (so scenarios that read
container usage are skipped).

## Install

```sh
brew install blairham/tap/k3s-provider   # a bottle; --build-from-source works too
make install          # or from a checkout, into $(go env GOPATH)/bin
```

chaos-lab finds `k3s-provider` on `PATH`. It needs a docker daemon: the one `DOCKER_HOST` names,
else the docker CLI's current context (colima, OrbStack, Rancher Desktop, Docker Desktop). Releases
are signed; see [SECURITY.md](SECURITY.md). The command line (`list`, `teardown`, `version`) is in
[docs/cli.md](docs/cli.md).

## Test

`make test` needs no docker. `make e2e` runs chaos-lab's `HardKillRecovery` in container mode twice
against two nginx replicas, each from nothing back to nothing, and fails if a run did not pass or
left anything behind: a container or network carrying its run id, a new dangling volume, a
kubeconfig entry, a changed current context, or provider state.
