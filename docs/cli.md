# Command reference

<!-- Generated from the commands' own help by `make docs`. Do not edit by hand. -->

```
k3s-provider <command> [options]
```

chaos-lab starts the binary itself (`chaos-lab run -provider k3s`);
these commands are for people. Errors go to standard error and the exit
code is 1.

| Command | What it does |
| --- | --- |
| [`list`](#list) | List the runs whose cluster is still standing |
| [`teardown`](#teardown) | Tear down runs by run id |
| [`version`](#version) | Print the version |

## list

List the runs whose cluster is still standing.

```text
Usage: k3s-provider list

  List every run whose k3s container is still on the docker host: one left
  by chaos-lab -keep, or by a run whose teardown failed. Prints the run id,
  the container and its state, one run per line. Remove one with teardown.
```

## teardown

Tear down runs by run id.

```text
Usage: k3s-provider teardown <run-id>...

  Tear each run down as chaos-lab does after a run: remove its k3s container
  with its volumes, its docker network, and its context, cluster and user
  from the kubeconfig they were added to. A run that is already gone is not
  an error. List the runs still standing with list.
```

## version

Print the version.

```text
Usage: k3s-provider version
```
