# A run, from nothing back to nothing

Every chaos-lab run in `container` mode gets its own [k3s](https://k3s.io) cluster in docker, and
nothing is left afterwards, even when chaos-lab or the provider is killed. The reasoning behind each
choice here is in [AGENTS.md](../../AGENTS.md#design-decisions).

## What a run does

For each run the provider:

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

The options that steer each step are in [the options reference](../reference/options.md).

## When something dies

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

## Where the docker daemon comes from

It needs a docker daemon: the one `DOCKER_HOST` names,
else the docker CLI's current context (colima, OrbStack, Rancher Desktop, Docker Desktop). Nothing
is written to the docker CLI's configuration.
