// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package kindaws runs the kind-aws command line's services install: the
// RDS, ElastiCache and MSK stand-ins, as an instance in a namespace. The CLI
// is the whole interface; kind-aws's packages are its own.
//
// The kind-aws it runs is the one pin/kind-compose.lock pins, through
// `kind-compose plugin exec kind-aws`: kind-compose fetches that release's
// signed plugin, verifies it, and runs it as kind-aws's CLI, so no kind-aws
// needs installing. The kind-aws option names a binary to run instead.
package kindaws

import (
	"context"
	"embed"
	"os"
	"path/filepath"

	"github.com/blairham/k3s-provider/internal/run"
)

//go:embed pin/kind-compose.yml pin/kind-compose.lock
var pin embed.FS

// CLI runs one kind-aws: Bin with Args before kind-aws's own, in Dir.
type CLI struct {
	// Bin is the binary: a path, or a name looked up on PATH.
	Bin string
	// Args come before kind-aws's own arguments.
	Args []string
	// Dir is where Bin runs; empty is this process's working directory.
	Dir string
}

// Pinned is the kind-aws the lock pins, run with kindCompose: it writes the
// lock and its kind-compose.yml to dir, from which plugin exec reads them.
func Pinned(dir, kindCompose string) (CLI, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return CLI{}, err
	}
	for _, name := range []string{"kind-compose.yml", "kind-compose.lock"} {
		b, err := pin.ReadFile("pin/" + name)
		if err != nil {
			return CLI{}, err
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			return CLI{}, err
		}
	}
	return CLI{Bin: kindCompose, Args: []string{"plugin", "exec", "kind-aws", "--"}, Dir: dir}, nil
}

// ServicesInstall is `kind-aws services install`: the file's rds, elasticache
// and msk sections as the instance in namespace, waited for until ready. The
// cluster is always an explicit kubeconfig and context.
func (c CLI) ServicesInstall(
	ctx context.Context, kubeconfig, kubeContext, namespace, file string, line func(string),
) error {
	args := append(append([]string{}, c.Args...), "services", "install",
		"-context", kubeContext, "-kubeconfig", kubeconfig, "-namespace", namespace, "-f", file)
	return run.StreamIn(ctx, c.Dir, line, nil, c.Bin, args...)
}
