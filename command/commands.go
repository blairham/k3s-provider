// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package command is k3s-provider's command line, laid out as
// Nomad's is: one type per command, each embedding Meta, gathered by Commands
// into a hashicorp/cli factory. When chaos-lab starts the binary, Main serves
// the provider plugin instead.
package command

import (
	"context"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/blairham/chaos-lab/pkg/chaos"
	sdk "github.com/blairham/chaos-lab/sdk/go/provider"
	"github.com/hashicorp/cli"

	"github.com/blairham/k3s-provider/internal/provider"
)

// parentPoll is how often the plugin checks that chaos-lab is still there.
const parentPoll = 250 * time.Millisecond

// Version is stamped via -ldflags at build time.
var Version = "dev"

// Name is the binary's name.
const Name = "k3s-provider"

// Command names, shared by the factory, each command's Name and the help.
const (
	cmdList     = "list"
	cmdTeardown = "teardown"
	cmdVersion  = "version"
)

// Commands returns every command by name.
func Commands(meta Meta) map[string]cli.CommandFactory {
	m := func() Meta { return meta }
	return map[string]cli.CommandFactory{
		cmdList:     func() (cli.Command, error) { return &ListCommand{Meta: m()}, nil },
		cmdTeardown: func() (cli.Command, error) { return &TeardownCommand{Meta: m()}, nil },
		cmdVersion:  func() (cli.Command, error) { return &VersionCommand{Meta: m()}, nil },
	}
}

// commonCommands lead the top-level help.
var commonCommands = []string{cmdList, cmdTeardown}

// Main serves the provider plugin when chaos-lab started this process (its
// handshake cookie is set), and runs the command line otherwise.
func Main(args []string) int {
	if os.Getenv(chaos.ProviderHandshake.MagicCookieKey) == chaos.ProviderHandshake.MagicCookieValue {
		p, err := provider.New(Version)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		// chaos-lab killed: tear this process's runs down, as it would have.
		go provider.WatchParent(parentPoll, func() {
			p.Abandon()
			os.Exit(0)
		})
		sdk.Serve(p)
		// chaos-lab shut the provider down: what it did not tear down, it
		// meant to keep.
		p.Shutdown()
		return 0
	}
	return Run(args, os.Stdin, os.Stdout, os.Stderr)
}

// Run runs the command line with the given streams and returns the exit code.
func Run(args []string, in io.Reader, out, errOut io.Writer) int {
	meta := Meta{UI: &cli.BasicUi{Reader: in, Writer: out, ErrorWriter: errOut}, Out: out, Err: errOut}
	c := &cli.CLI{
		Name:        Name,
		Version:     Version,
		Args:        args,
		Commands:    Commands(meta),
		HelpFunc:    helpFunc(),
		HelpWriter:  out,
		ErrorWriter: errOut,
	}
	code, err := c.Run()
	if err != nil {
		meta.UI.Error("Error executing CLI: " + err.Error())
		return 1
	}
	return code
}

// helpFunc lists the common commands first, then the rest, as Nomad does.
func helpFunc() cli.HelpFunc {
	return func(commands map[string]cli.CommandFactory) string {
		var b strings.Builder
		b.WriteString("Usage: k3s-provider [-version] [-help] <command> [args]\n\n")
		b.WriteString(styles.title.Render(Name) + ": chaos-lab's provider for Kubernetes in one container (k3s).\n")
		b.WriteString(
			"\nchaos-lab starts it as `chaos-lab run -provider k3s` (or `-mode container`);\nthese commands are for people.\n",
		)
		common := map[string]bool{}
		for _, n := range commonCommands {
			common[n] = true
		}
		var other []string
		for n := range commands {
			if !common[n] {
				other = append(other, n)
			}
		}
		sort.Strings(other)
		helpList(&b, commands, "Common commands", commonCommands)
		helpList(&b, commands, "Other commands", other)
		return b.String()
	}
}

// helpList writes one titled group of commands with their synopses.
func helpList(b *strings.Builder, commands map[string]cli.CommandFactory, title string, names []string) {
	b.WriteString("\n" + styles.heading.Render(title) + ":\n")
	width := 0
	for _, n := range names {
		width = max(width, len(n))
	}
	for _, n := range names {
		f, ok := commands[n]
		if !ok {
			continue
		}
		c, err := f()
		if err != nil {
			continue
		}
		fmt.Fprintf(b, "    %s    %s\n", styles.accent.Render(pad(n, width)), c.Synopsis())
	}
}

// helpText trims a command's help.
func helpText(s string) string { return strings.TrimSpace(s) }

func pad(s string, n int) string {
	if w := len([]rune(s)); w < n {
		return s + strings.Repeat(" ", n-w)
	}
	return s
}

// ctx is the context commands run under.
func ctx() context.Context { return context.Background() }
