// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package kc runs the kind-compose command line: config, up and describe. The
// CLI and its JSON are the whole interface, never kind-compose's code. There
// is no down: a run's cluster goes with everything in it.
package kc

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/blairham/k3s-provider/internal/run"
)

// Project is a kind-compose project: the global options every command takes.
type Project struct {
	Name string
	// Config is the kind-compose.yml naming the target; "" for Model, which
	// needs no cluster.
	Config string
	// StateDir is where kind-compose keeps the project's own state.
	StateDir string
	Files    []string
}

func (p Project) args(cmd ...string) []string {
	var a []string
	if p.Config != "" {
		a = append(a, "--config", p.Config)
	}
	for _, f := range p.Files {
		a = append(a, "--file", f)
	}
	return append(append(a, "--project-name", p.Name), cmd...)
}

func (p Project) env() []string { return []string{"KIND_COMPOSE_STATE_DIR=" + p.StateDir} }

// Model is the part of a resolved compose project the provider reads.
type Model struct {
	Services map[string]struct {
		Image string          `json:"image,omitempty"`
		Build json.RawMessage `json:"build,omitempty"`
		// Environment is the service's environment, as docker compose
		// resolves it: a map of name to value.
		Environment map[string]any `json:"environment,omitempty"`
		// Ext is the service's x-kind-compose.
		Ext map[string]any `json:"x-kind-compose,omitempty"`
	} `json:"services"`
}

// Built are the services whose image the project builds, with the image name
// each declares ("" when none).
func (m *Model) Built() map[string]string {
	out := map[string]string{}
	for name, s := range m.Services {
		if len(s.Build) > 0 && string(s.Build) != "null" {
			out[name] = s.Image
		}
	}
	return out
}

// Description is `kind-compose describe`'s JSON, as far as it is read.
type Description struct {
	Context   string    `json:"context"`
	Namespace string    `json:"namespace"`
	Services  []Service `json:"services"`
}

// Service is one service of a Description.
type Service struct {
	Controller *struct {
		Kind string `json:"kind"`
		Name string `json:"name"`
	} `json:"controller,omitempty"`
	MatchLabels map[string]string `json:"matchLabels"`
	Name        string            `json:"name"`
	Container   string            `json:"container"`
}

// CLI runs one kind-compose binary.
type CLI struct {
	// Bin is the binary: a path, or a name looked up on PATH.
	Bin string
}

// Model is `kind-compose config`: the project as docker compose resolves it.
// It reads the YAML: docker compose's JSON leaves out a service's extensions,
// x-kind-compose among them.
func (c CLI) Model(ctx context.Context, p Project) (*Model, error) {
	var m Model
	if err := c.read(ctx, p, &m, func(b []byte, v any) error { return yaml.Unmarshal(b, v) }, "config"); err != nil {
		return nil, err
	}
	if len(m.Services) == 0 {
		return nil, errors.New("kind-compose config: the project has no services")
	}
	return &m, nil
}

// Up is `kind-compose up --detach --wait`. Every output line goes to line.
func (c CLI) Up(ctx context.Context, p Project, line func(string)) error {
	return run.Stream(ctx, line, p.env(), c.Bin, p.args("up", "--detach", "--wait")...)
}

// Describe is `kind-compose describe`.
func (c CLI) Describe(ctx context.Context, p Project) (*Description, error) {
	var d Description
	if err := c.read(ctx, p, &d, json.Unmarshal, "describe"); err != nil {
		return nil, err
	}
	return &d, nil
}

// read runs a command and reads its stdout into out with unmarshal.
func (c CLI) read(
	ctx context.Context, p Project, out any, unmarshal func([]byte, any) error, cmd ...string,
) error {
	var stdout, stderr bytes.Buffer
	ex := exec.CommandContext(ctx, c.Bin, p.args(cmd...)...) //nolint:gosec // the kind-compose the options name
	ex.Env = append(os.Environ(), p.env()...)
	ex.Stdout, ex.Stderr = &stdout, &stderr
	if err := ex.Run(); err != nil {
		return fmt.Errorf("kind-compose %s: %w: %s", cmd[0], err, strings.TrimSpace(stderr.String()))
	}
	if err := unmarshal(stdout.Bytes(), out); err != nil {
		return fmt.Errorf("kind-compose %s: unreadable output: %w", cmd[0], err)
	}
	return nil
}
