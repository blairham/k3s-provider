# Getting started

This walks through one chaos-lab run in `container` mode on a laptop: a k3s cluster comes up in
docker, chaos-lab hard-kills two nginx pods through Chaos Mesh and checks they come back, and the
cluster is gone afterwards. It takes about two minutes, most of it Chaos Mesh starting.

## What you need

- A docker daemon: the one `DOCKER_HOST` names, else the docker CLI's current context (colima,
  OrbStack, Rancher Desktop, Docker Desktop). The run starts one privileged container.
- [chaos-lab](https://github.com/blairham/chaos-lab) v0.11.0 or later (this was run with v0.13.0).
- Go, to build the provider from this checkout and the example scenario.

kind-compose is not needed for this walkthrough: only compose projects and `services` use it.

## 1. Build the provider

```sh
make build        # build/k3s-provider
```

chaos-lab never looks for a provider on `PATH`. Here it is run by its path; to use a released
build instead, see [Using a released build](#using-a-released-build).

## 2. Get a scenario

A scenario is a plugin binary named `<name>-scenario` in chaos-lab's plugin dir. Build chaos-lab's
example `HardKillRecovery` into a directory of your own and point chaos-lab at it:

```sh
export CHAOS_LAB_PLUGIN_DIR=$HOME/chaos-lab-plugins
GOBIN=$CHAOS_LAB_PLUGIN_DIR go install github.com/blairham/chaos-lab/examples/scenarios/go/hardkill@v0.13.0
mv $CHAOS_LAB_PLUGIN_DIR/hardkill $CHAOS_LAB_PLUGIN_DIR/hardkill-scenario
chaos-lab list
```

```text
SCENARIO          PLUGIN             REQUIRES     DESCRIPTION
HardKillRecovery  hardkill-scenario  infra-fault  SIGKILL every pod of a component; assert it is replaced and ready again within a timeout.
```

## 3. Run it

From this checkout, against `e2e/testdata/web.yaml` (a Deployment of two nginx replicas, ready on
`/` at port 80):

```sh
chaos-lab run -no-history -s HardKillRecovery --set component=web -provider ./build/k3s-provider \
  -provider-opt manifest=e2e/testdata/web.yaml \
  -provider-opt component.web=app=web -provider-opt workload.web=Deployment/web \
  -provider-opt http-port.web=80 -provider-opt ready-path.web=/
```

```text
  > starting rancher/k3s:v1.37.4-k3s1@sha256:df13d70f3ae9f8b4fc60516ef6c78d6f7da7367e41016611ed9a7f2e9b804f9a on network k3s-provider-chaos-15add32592 (10.213.214.2), API on 127.0.0.1:52056
  > context k3s-provider-chaos-15add32592 added to /path/to/kubeconfig (the current context is unchanged)
  > installing Chaos Mesh 2.8.10
  > Chaos Mesh 2.8.10 ready in 1m35s
  > Prometheus scraping the cluster: monitoring/prometheus:web
  > applying 1 object(s) into namespace chaos-15add32592
  > cluster ready: context k3s-provider-chaos-15add32592, namespace chaos-15add32592
  > hard-killing 2 pod(s) of web: [web-788c5757c-cx7wc web-788c5757c-gz8km]
  > after recovery: 2 pod(s) [web-788c5757c-cx7wc web-788c5757c-gz8km]
  > pod web-788c5757c-cx7wc: same uid, restarts 0 -> 1
  > pod web-788c5757c-gz8km: same uid, restarts 0 -> 1
  > kill evidence: 2 restarted in place, 0 replaced
  > tearing down environment chaos-15add32592
  > removed container k3s-provider-chaos-15add32592
  > removed network k3s-provider-chaos-15add32592
PASS  HardKillRecovery  web recovered from a hard kill within 1m0s
```

"Same uid, restarts 0 -> 1" is chaos-lab's evidence that the kill went through Chaos Mesh: the
containers were killed in place, not the pods deleted and replaced. The exit status is 0 for PASS.

## 4. Check nothing is left

```sh
./build/k3s-provider list
docker ps -a -q --filter label=io.github.blairham.k3s-provider.run
```

Both print nothing: no run is standing, and the container, its network and the kubeconfig
context are gone. Run with `chaos-lab run -keep` to leave the cluster up instead; `list` then shows it
and `k3s-provider teardown <run id>` removes it.

## Using a released build

Require the provider in your project's `chaos-lab.yaml`:

```yaml
requires:
  providers:
    chaos-lab/provider/k3s: "~> 0.1"
```

and chaos-lab fetches the signed build from `ghcr.io/blairham/chaos-lab/provider/k3s`, verifies it
and pins it in `chaos-lab.lock` on first use (`chaos-lab init` does it up front). Then `-provider k3s`
runs that build, and so does a mode, so `chaos-lab run -s HardKillRecovery --set component=web -mode
container` is enough with:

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

To run a local build under that name instead,
`chaos-lab dev link chaos-lab/provider/k3s <checkout>`; `make install` puts one in
`$(go env GOPATH)/bin` to link.

## Next

- [Provider options](reference/options.md): compose projects, AWS stand-ins, S3 and IAM, and turning
  Chaos Mesh or Prometheus off.
- [A run, from nothing back to nothing](architecture/run-lifecycle.md): what each run does, and what
  happens when something is killed.
- [Command reference](cli.md): `list`, `teardown` and `version`.
