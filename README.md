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
6. deploys the environment the scenario brings (its compose files, or the one it declares), or the
   compose files you name, into that namespace with
   [kind-compose](https://github.com/blairham/kind-compose), building its images;
7. server-side applies the manifests you name into it,
   and waits until its Deployments, StatefulSets and DaemonSets are ready;
8. hands chaos-lab the context, the namespace, each component's pod selector, and the Prometheus,
   Redis and Kafka endpoints;
9. after the run, removes the container with its volumes, the network, the context and the images built
   for the run.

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
| `file` | compose files to deploy with kind-compose (comma-separated paths) |
| `kind-compose` | the kind-compose binary (default: `kind-compose` on `PATH`; v0.5.0 or later) |
| `component.<name>` | a component's pod label selector, `key=value[,key=value...]` |
| `workload.<name>` | its controller, `Deployment/<name>` or `StatefulSet/<name>`, for Scale |
| `http-port.<name>`, `ready-path.<name>` | what chaos-lab's HTTP primitives use |
| `container.<name>` | the container for logs and exec |
| `image` | another k3s image (default: the pinned `rancher/k3s`) |
| `chaos-mesh` | install Chaos Mesh: `true` (default) or `false` |
| `chaos-mesh-version` | another Chaos Mesh chart version (default `2.8.10`) |
| `prometheus` | install Prometheus: `true` (default) or `false` |
| `prometheus-endpoint` | read another Prometheus instead: `<namespace>/<service>:<port>` or a URL |
| `services` | a `kind-aws.yml` whose `rds`, `elasticache`, `msk` and `s3` sections to install, and whose `podIdentity` entries are IAM users for your manifests' pods |
| `kind-aws` | a kind-aws binary (v0.12.0 or later) for kind-compose to run as its kind-aws target instead of the pinned release, as a dev override; unset, the release the provider pins |

Unknown keys, and per-component keys for a component that neither `component.<name>` nor a compose
service names, are errors.

**AWS stand-ins.** With `services`, chaos-lab's `redis` endpoint is the file's first ElastiCache
replication group (TLS checked against its primary endpoint name, its AUTH token) and `kafka` its first
MSK cluster at its real broker names, on its most guarded open listener (SASL/SCRAM with the first
`scramSecrets` user, else TLS, else plaintext), exactly as in kind-compose-provider's local mode. They go
in before your manifests, so your pods find them by their AWS names.

**S3 and IAM.** `s3:` gets the run its own S3 (SeaweedFS, buckets addressed by path), and an RDS instance with
`iamDatabaseAuthenticationEnabled` takes RDS IAM tokens. k3s has no Pod Identity, so each `podIdentity:` entry
is an IAM user with static keys in the run's `kind-aws-iam` Secret, its grants (`s3: {read, write}`,
`rds.connect`) as written, and its `namespace:` the run's (what the file means on EKS is not read here). The
provider hands the keys to your manifests: every container of a pod template that runs as an entry's
`serviceAccountName`, in the run's namespace, gets `AWS_ACCESS_KEY_ID` and `AWS_SECRET_ACCESS_KEY` from that
Secret, and `AWS_ENDPOINT_URL_STS`, `AWS_ENDPOINT_URL_S3` (with `s3:`) and `AWS_REGION`, each only where the
container does not set it. A compose project's service gets the same when its
`x-kind-compose: {serviceAccount: <name>}` is an entry's, through an override the run layers last (its keys by
`x-kind-compose.secretEnv`, so kind-compose v0.9.0 or later; the service's own `environment` and `secretEnv`
win). The run's STS answers for them as `user/<run id>.<serviceAccount>`. kind-aws creates each entry's
ServiceAccount in the run's namespace when it does not exist.

**Compose projects.** A scenario's own environment files win, then the environment it declares, then
`file`; a scenario that brings its own replaces `manifest` and `component.<name>` too. Every compose
service is a component, with its selector and workload from what kind-compose deployed; set
`http-port.<service>` and `ready-path.<service>` for the HTTP primitives. A declared environment's `tls` knob
makes its component's HTTP primitives use https, and the components it marks `kafka_broker` (`kafka` is
one by default) become the `kafka` endpoint, each at its Service on port 9092, unless the run's
services hand over a `kafka` endpoint. Its `readiness_http_path` knob needs kind-compose v0.12.0 or
later. A few things follow from the
cluster being a `context:` target to kind-compose:

- Images the project builds are pushed to a registry inside the run's cluster, published on a free port
  of `127.0.0.1` and started only when there is something to build. A built service whose `image:`
  names a real registry is refused: kind-compose would push it there.
- A service that is hard-killed needs `restart: always` (or `unless-stopped`) to come back.
- Published `ports:` become a LoadBalancer Service inside the cluster and are not forwarded to this
  machine, so concurrent runs never fight over a port.
- Bind mounts are refused; use `configs:` or build the files in.
- A built service with an `image:` of its own leaves that tag in docker, as `docker compose build` does.

With `chaos-mesh=false` a hard kill is a pod delete, which needs a controller.

Chaos Mesh's chart is downloaded once into the provider's own Helm cache
(`$XDG_CACHE_HOME/k3s-provider/helm`), never your Helm config. Its images are pulled into each
run's cluster, which is new every time. It adds about 15s to a run and about 200 MiB to the
cluster's memory (one controller, the daemon and its DNS server).

## Install

chaos-lab installs it. Require it in your project's `chaos-lab.yaml`:

```yaml
requires:
  providers:
    chaos-lab/provider/k3s: "~> 0.1"
```

and chaos-lab fetches the signed build from `ghcr.io/blairham/chaos-lab/provider/k3s`, verifies it
and pins it in `chaos-lab.lock` on first use (`chaos-lab init` does it up front). To run a local build
instead, `chaos-lab dev link chaos-lab/provider/k3s <checkout>`; `make install` puts one in
`$(go env GOPATH)/bin`, which chaos-lab finds on `PATH` when the project does not require the
provider.

Compose projects (a scenario's own environment, or `file`) need kind-compose v0.6.0 or later, and `services`
v0.7.0 or later (`blairham/tap/kind-compose`). `services` needs no kind-aws install: the provider writes a
kind-compose project whose one target is kind-aws's target provider, adopting the run's cluster by its
context, and kind-compose fetches the signed kind-aws plugin this provider's release pins
(`internal/kindaws/pin/kind-compose.lock`), verifies it, and has it install the services.

It needs a docker daemon: the one `DOCKER_HOST` names,
else the docker CLI's current context (colima, OrbStack, Rancher Desktop, Docker Desktop). Releases
are signed; see [SECURITY.md](SECURITY.md). The command line (`list`, `teardown`, `version`) is in
[docs/cli.md](docs/cli.md).

## Test

`make test` needs no docker. With kind-compose on `PATH`, `make e2e` runs chaos-lab's `HardKillRecovery` twice,
`CPUStressStaysReady`, `RedisRoundTrip`, `KafkaRoundTrip`, `DeclaredEnvironmentRecovery`, and
`HardKillRecovery` on an image the run builds, in container mode, each from nothing back to nothing, and fails if a run did not pass, if
its pods were replaced rather than restarted in place (the kill did not go through Chaos Mesh), or
if it left anything behind: a container or network carrying its run id, a new dangling volume, a
kubeconfig entry, a changed current context, or provider state.
