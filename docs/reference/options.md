# Provider options

Every option the provider reads, passed as `-provider-opt key=value` on the chaos-lab command line, or
under a mode's `options:` in a chaos-lab config:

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

The command line the provider answers to directly (`list`, `teardown`, `version`) is in
[the command reference](../cli.md).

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

## AWS stand-ins

With `services`, chaos-lab's `redis` endpoint is the file's first ElastiCache
replication group (TLS checked against its primary endpoint name, its AUTH token) and `kafka` its first
MSK cluster at its real broker names, on its most guarded open listener (SASL/SCRAM with the first
`scramSecrets` user, else TLS, else plaintext), exactly as in kind-compose-provider's local mode. They go
in before your manifests, so your pods find them by their AWS names.

`services` needs no kind-aws install: the provider writes a kind-compose project whose one target is
kind-aws's target provider, adopting the run's cluster by its context, and kind-compose fetches the signed
kind-aws plugin this provider's release pins (`internal/kindaws/pin/kind-compose.lock`), verifies it, and
has it install the services. It needs kind-compose v0.7.0 or later.

## S3 and IAM

`s3:` gets the run its own S3 (SeaweedFS, buckets addressed by path), and an RDS instance with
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

## Compose projects

A scenario's own environment files win, then the environment it declares, then
`file`; a scenario that brings its own replaces `manifest` and `component.<name>` too. Every compose
service is a component, with its selector and workload from what kind-compose deployed; set
`http-port.<service>` and `ready-path.<service>` for the HTTP primitives. A declared environment's `tls` knob
makes its component's HTTP primitives use https, and the components it marks `kafka_broker` (`kafka` is
one by default) become the `kafka` endpoint, each at its Service on port 9092, unless the run's
services hand over a `kafka` endpoint. Its `readiness_http_path` knob needs kind-compose v0.12.0 or
later. Compose projects need kind-compose v0.6.0 or later (`blairham/tap/kind-compose`). A few things
follow from the cluster being a `context:` target to kind-compose:

- Images the project builds are pushed to a registry inside the run's cluster, published on a free port
  of `127.0.0.1` and started only when there is something to build. A built service whose `image:`
  names a real registry is refused: kind-compose would push it there.
- A service that is hard-killed needs `restart: always` (or `unless-stopped`) to come back.
- Published `ports:` become a LoadBalancer Service inside the cluster and are not forwarded to this
  machine, so concurrent runs never fight over a port.
- Bind mounts are refused; use `configs:` or build the files in.
- A built service with an `image:` of its own leaves that tag in docker, as `docker compose build` does.

## Chaos Mesh

With `chaos-mesh=false` a hard kill is a pod delete, which needs a controller.

Chaos Mesh's chart is downloaded once into the provider's own Helm cache
(`$XDG_CACHE_HOME/k3s-provider/helm`), never your Helm config. Its images are pulled into each
run's cluster, which is new every time. It adds about 15s to a run and about 200 MiB to the
cluster's memory (one controller, the daemon and its DNS server).
