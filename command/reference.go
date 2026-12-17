// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package command

import (
	"fmt"
	"sort"
	"strings"

	"github.com/hashicorp/cli"
)

// Reference is docs/cli.md: every command's help, as the binary prints it.
// TestCLIReferenceIsCurrent fails when the file is out of date, and
// `make docs` rewrites it.
func Reference() string {
	cmds := Commands(Meta{UI: cli.NewMockUi()})
	names := make([]string, 0, len(cmds))
	for n := range cmds {
		names = append(names, n)
	}
	rank := map[string]int{}
	for i, n := range commonCommands {
		rank[n] = i + 1
	}
	sort.Slice(names, func(i, j int) bool {
		ri, rj := rank[names[i]], rank[names[j]]
		if (ri == 0) != (rj == 0) {
			return ri != 0
		}
		if ri != rj {
			return ri < rj
		}
		return names[i] < names[j]
	})

	var b strings.Builder
	b.WriteString("# Command reference\n\n")
	b.WriteString("<!-- Generated from the commands' own help by `make docs`. Do not edit by hand. -->\n\n")
	b.WriteString("```\nk3s-provider <command> [options]\n```\n\n")
	b.WriteString("chaos-lab starts the binary itself (`chaos-lab run -provider k3s`);\n")
	b.WriteString("these commands are for people. Errors go to standard error and the exit\n")
	b.WriteString("code is 1.\n\n")
	b.WriteString("| Command | What it does |\n| --- | --- |\n")
	for _, n := range names {
		c, err := cmds[n]()
		if err != nil {
			continue
		}
		fmt.Fprintf(&b, "| [`%s`](#%s) | %s |\n", n, n, c.Synopsis())
	}
	for _, n := range names {
		c, err := cmds[n]()
		if err != nil {
			continue
		}
		fmt.Fprintf(&b, "\n## %s\n\n%s.\n\n```text\n%s\n```\n", n, c.Synopsis(), strings.TrimSpace(c.Help()))
	}
	return b.String()
}
