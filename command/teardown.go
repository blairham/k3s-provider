// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"fmt"

	"github.com/blairham/chaos-lab/pkg/chaos"

	"github.com/blairham/k3s-provider/internal/provider"
)

// TeardownCommand tears runs down by hand, as chaos-lab does at the end of
// a run.
type TeardownCommand struct{ Meta }

// Name is the command's name.
func (c *TeardownCommand) Name() string { return cmdTeardown }

// Synopsis implements cli.Command.
func (c *TeardownCommand) Synopsis() string { return "Tear down runs by run id" }

// Help implements cli.Command.
func (c *TeardownCommand) Help() string {
	return helpText(`
Usage: k3s-provider teardown <run-id>...

  Tear each run down as chaos-lab does after a run: remove its k3s container
  with its volumes, its docker network, and its context, cluster and user
  from the kubeconfig they were added to. A run that is already gone is not
  an error. List the runs still standing with list.

  It also sweeps, as list does: runs whose provider died without tearing
  them down, and that were not kept, are torn down too.
`)
}

// Run implements cli.Command.
func (c *TeardownCommand) Run(args []string) int {
	runs, ok := c.Parse(c.Name(), nil, args)
	if !ok {
		return 1
	}
	if len(runs) == 0 {
		c.UI.Error("teardown needs at least one run id; see list")
		return 1
	}
	p, err := provider.New(Version)
	if err != nil {
		c.UI.Error(err.Error())
		return 1
	}
	code := 0
	if !sweep(c.Meta) {
		code = 1
	}
	for _, id := range runs {
		if err := p.Teardown(ctx(), &chaos.TeardownRequest{RunId: id}, uiProgress{c.Meta}); err != nil {
			c.UI.Error(fmt.Sprintf("%s: %v", id, err))
			code = 1
			continue
		}
		c.UI.Output(styles.accent.Render("✔") + " " + id + " torn down")
	}
	return code
}

// sweep tears down the runs whose provider died, and reports them; false
// if it failed.
func sweep(m Meta) bool {
	p, err := provider.New(Version)
	if err != nil {
		m.UI.Error(err.Error())
		return false
	}
	swept, err := p.Sweep(ctx(), uiProgress{m})
	for _, id := range swept {
		m.UI.Output(styles.accent.Render("✔") + " " + id + " swept: its provider is gone")
	}
	if err != nil {
		m.UI.Error("sweep: " + err.Error())
		return false
	}
	return true
}

// uiProgress prints a teardown's steps.
type uiProgress struct{ m Meta }

func (p uiProgress) Step(text string)           { p.m.UI.Info("  " + text) }
func (p uiProgress) Log(component, line string) { p.m.UI.Info("  " + component + ": " + line) }
