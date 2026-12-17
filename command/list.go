// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"fmt"

	"github.com/blairham/k3s-provider/internal/k3s"
)

// ListCommand lists the runs whose k3s container is still on the docker host.
type ListCommand struct{ Meta }

// Name is the command's name.
func (c *ListCommand) Name() string { return cmdList }

// Synopsis implements cli.Command.
func (c *ListCommand) Synopsis() string { return "List the runs whose cluster is still standing" }

// Help implements cli.Command.
func (c *ListCommand) Help() string {
	return helpText(`
Usage: k3s-provider list

  List every run whose k3s container is still on the docker host: one left
  by chaos-lab -keep, or by a run whose teardown failed. Prints the run id,
  the container and its state, one run per line. Remove one with teardown.

  First it sweeps: a run whose provider process died without tearing it down
  (and that was not kept) is torn down, and says so.
`)
}

// Run implements cli.Command.
func (c *ListCommand) Run(args []string) int {
	rest, ok := c.Parse(c.Name(), nil, args)
	if !ok {
		return 1
	}
	if len(rest) > 0 {
		c.UI.Error(fmt.Sprintf("list takes no arguments, got %v", rest))
		return 1
	}
	if !sweep(c.Meta) {
		return 1
	}
	runs, err := k3s.List(ctx())
	if err != nil {
		c.UI.Error(err.Error())
		return 1
	}
	for _, r := range runs {
		c.UI.Output(fmt.Sprintf("%s\t%s\t%s", r.ID, r.Container, r.State))
	}
	return 0
}
