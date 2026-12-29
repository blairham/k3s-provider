# k3s-provider (archived)

**This repository is archived and no longer maintained.** Its last release is
[v0.5.0](https://github.com/blairham/k3s-provider/releases/tag/v0.5.0).

It was a [chaos-lab](https://github.com/blairham/chaos-lab) provider plugin for its `container` run
mode: one k3s server in one docker container per run, with Kubernetes manifests or compose projects
deployed into it, and torn down afterwards.

## What replaced it

From chaos-lab v0.14.0, chaos-lab has no provider plugins. Environments are **backends** in
`backends.yaml`, the file every tool on [stack-spec](https://github.com/blairham/stack-spec) reads.
chaos-lab brings them up through the [cluster-providers](https://github.com/blairham/cluster-providers)
runtime, whose `k3s` provider plugin (`cluster/provider/k3s`) makes the same one-container cluster,
and deploys the scenario's stack with a stack-spec engine.

| This provider | chaos-lab v0.14.0 and later |
| --- | --- |
| `-provider k3s`, `-mode container` | a backend with `cluster: {provider: k3s}` |
| Chaos Mesh and Prometheus | `addons: [{name: chaosmesh}, {name: prometheus}]` |
| manifests (`manifest`) or a compose file (`file`) | a stack-spec `stack.yaml`, passed with `-stack` |
| a scenario's declared environment | the same declaration, rendered by chaos-lab's `sdk/go/stackrender` |
| kind-aws stand-ins (`services`) | not yet: [chaos-lab#119](https://github.com/blairham/chaos-lab/issues/119) |
| teardown by label, a sweep of abandoned runs | a run deletes the cluster it created; a later run reuses one a killed run left, and never deletes it, so remove that one by hand |

Start with chaos-lab's
[Migrating from providers](https://github.com/blairham/chaos-lab/blob/main/docs/migrating-from-providers.md).
A chaos-lab v0.14.0 config that still names this provider fails with an error that writes out a
`backends.yaml` to start from.

## If you still run it

Releases up to v0.5.0 stay published and signed, and work with chaos-lab v0.13 and earlier. Nothing
new will be fixed or released. Before you move to chaos-lab v0.14.0, `k3s-provider list` and
`k3s-provider teardown` from the last release remove runs it left behind. Then remove
`chaos-lab/provider/k3s` from `requires.providers`.

## License

[Apache License 2.0](LICENSE).
