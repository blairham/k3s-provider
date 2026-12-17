# k3s-provider

A [chaos-lab](https://github.com/blairham/chaos-lab) provider for its `container` run mode:
Kubernetes in one container. Every run gets its own [k3s](https://k3s.io) cluster in docker, and
nothing is left afterwards, even when chaos-lab or the provider is killed.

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
3. installs a pinned [Chaos Mesh](https://chaos-mesh.org) (chart 2.8.10, the same as
   kind-compose-provider's, pointed at k3s's containerd socket), so chaos-lab's hard kill, network,
   IO and stress faults work;
4. applies a pinned Prometheus that scrapes the cluster's container CPU and memory, so scenarios that
   read container usage run;
5. creates a namespace named after the run id and, with `services=<kind-aws.yml>`, installs
   [kind-aws](https://github.com/blairham/kind-aws)'s RDS, ElastiCache and MSK stand-ins into it at the
   AWS names the file declares;
6. server-side applies the manifests you name into it,
   and waits until its Deployments, StatefulSets and DaemonSets are ready;
7. hands chaos-lab the context, the namespace, each component's pod selector, and the Prometheus,
   Redis and Kafka endpoints;
8. after the run, removes the container with its volumes, the network and the context.

A cluster does not outlive its run unless you ask:

- **The provider is killed** (even `kill -9`): the cluster stops within seconds and docker removes
  its container. k3s runs under a small wrapper that stops it when its stdin closes, and the
  provider holds that stdin for the run's lifetime, so the operating system closes it when the
  provider exits. The run's network, kubeconfig entry and record are swept by the next run, or by
  `k3s-provider list` or `teardown`.
- **chaos-lab is killed**: the provider sees its parent go and tears the run down as chaos-lab
  would have, then exits.
- **`chaos-lab -keep`**: the cluster stays up after chaos-lab exits. `k3s-provider list` shows it
  and `k3s-provider teardown <run id>` removes it.

A sweep removes only runs whose provider process is dead and whose container is gone, and never a
kept run.

## Options (`-provider-opt key=value`)

| Key | |
| --- | --- |
| `manifest` | Kubernetes manifests to apply into the run's namespace (comma-separated paths) |
| `component.<name>` | a component's pod label selector, `key=value[,key=value...]` |
| `workload.<name>` | its controller, `Deployment/<name>` or `StatefulSet/<name>`, for Scale |
| `http-port.<name>`, `ready-path.<name>` | what chaos-lab's HTTP primitives use |
| `container.<name>` | the container for logs and exec |
| `image` | another k3s image (default: the pinned `rancher/k3s`) |
| `chaos-mesh` | install Chaos Mesh: `true` (default) or `false` |
| `chaos-mesh-version` | another Chaos Mesh chart version (default `2.8.10`) |
| `prometheus` | install Prometheus: `true` (default) or `false` |
| `prometheus-endpoint` | read another Prometheus instead: `<namespace>/<service>:<port>` or a URL |
| `services` | a `kind-aws.yml` whose `rds`, `elasticache` and `msk` sections to install |
| `kind-aws` | the kind-aws binary (default: `kind-aws` on `PATH`; v0.4.0 or later) |

Unknown keys, and per-component keys for a component without `component.<name>`, are errors.

**AWS stand-ins.** With `services`, chaos-lab's `redis` endpoint is the file's first ElastiCache
replication group (TLS checked against its primary endpoint name, its AUTH token) and `kafka` its first
MSK cluster at its real broker names, on its most guarded open listener (SASL/SCRAM with the first
`scramSecrets` user, else TLS, else plaintext), exactly as in kind-compose-provider's local mode. They go
in before your manifests, so your pods find them by their AWS names. `kind-aws services install` has no
S3 or Pod Identity; the run says so when the file declares them.

Not yet: a scenario's own environment files or declared environment (refused, for now). With `chaos-mesh=false` a hard kill
is a pod delete, which needs a controller.

Chaos Mesh's chart is downloaded once into the provider's own Helm cache
(`$XDG_CACHE_HOME/k3s-provider/helm`), never your Helm config. Its images are pulled into each
run's cluster, which is new every time. It adds about 15s to a run and about 200 MiB to the
cluster's memory (one controller, the daemon and its DNS server).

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

`make test` needs no docker. With kind-aws on `PATH`, `make e2e` runs chaos-lab's `HardKillRecovery` twice,
`CPUStressStaysReady`, `RedisRoundTrip` and `KafkaRoundTrip` in container mode, each from nothing back to nothing, and fails if a run did not pass, if
its pods were replaced rather than restarted in place (the kill did not go through Chaos Mesh), or
if it left anything behind: a container or network carrying its run id, a new dangling volume, a
kubeconfig entry, a changed current context, or provider state.
