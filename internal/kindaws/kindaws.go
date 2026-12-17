// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package kindaws runs the kind-aws command line's services install: the
// RDS, ElastiCache and MSK stand-ins, as an instance in a namespace. The CLI
// is the whole interface; kind-aws's packages are its own.
package kindaws

import (
	"context"

	"github.com/blairham/k3s-provider/internal/run"
)

// CLI runs one kind-aws binary.
type CLI struct {
	// Bin is the binary: a path, or a name looked up on PATH.
	Bin string
}

// ServicesInstall is `kind-aws services install`: the file's rds, elasticache
// and msk sections as the instance in namespace, waited for until ready. The
// cluster is always an explicit kubeconfig and context.
func (c CLI) ServicesInstall(
	ctx context.Context, kubeconfig, kubeContext, namespace, file string, line func(string),
) error {
	return run.Stream(ctx, line, nil, c.Bin, "services", "install",
		"-context", kubeContext, "-kubeconfig", kubeconfig, "-namespace", namespace, "-f", file)
}
