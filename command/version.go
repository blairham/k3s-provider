// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

// VersionCommand prints the version.
type VersionCommand struct{ Meta }

// Name is the command's name.
func (c *VersionCommand) Name() string { return cmdVersion }

// Synopsis implements cli.Command.
func (c *VersionCommand) Synopsis() string { return "Print the version" }

// Help implements cli.Command.
func (c *VersionCommand) Help() string { return "Usage: k3s-provider version" }

// Run implements cli.Command.
func (c *VersionCommand) Run(args []string) int {
	if _, ok := c.Parse(c.Name(), nil, args); !ok {
		return 1
	}
	c.UI.Output(Name + " " + Version)
	return 0
}
