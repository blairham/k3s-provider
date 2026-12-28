# k3s-provider docs

## Using it

| Doc | What it covers |
|---|---|
| [getting-started.md](getting-started.md) | **Start here.** One chaos-lab run in `container` mode: a cluster up, two pods hard-killed and recovered, nothing left |

## Reference

| Doc | What it covers |
|---|---|
| [reference/options.md](reference/options.md) | Every `-provider-opt`: manifests, compose projects, AWS stand-ins, S3 and IAM, Chaos Mesh and Prometheus |
| [cli.md](cli.md) | `list`, `teardown` and `version`, generated from the commands' own help by `make docs` |

## Design

| Doc | What it covers |
|---|---|
| [architecture/run-lifecycle.md](architecture/run-lifecycle.md) | What each run does, and what happens when the provider or chaos-lab is killed |
| [../AGENTS.md](../AGENTS.md#design-decisions) | Every design decision, with its reason |
