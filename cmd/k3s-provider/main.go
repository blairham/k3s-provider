// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Command k3s-provider is chaos-lab's k3s provider. Started by chaos-lab it
// serves the provider plugin; run by a person it is a small command line
// (list, teardown, version).
package main

import (
	"os"

	"github.com/blairham/k3s-provider/command"
)

func main() { os.Exit(command.Main(os.Args[1:])) }
