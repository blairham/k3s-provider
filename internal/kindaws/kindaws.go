// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package kindaws installs a run's AWS stand-ins (RDS, ElastiCache, MSK, S3)
// as a kind-compose project whose one target is the kind-aws target
// provider: kind-compose fetches the release pin/kind-compose.lock pins,
// verifies it, and has it install the services into the run's namespace of
// the run's own k3s, which the target's kind-aws.yml adopts by its context.
// So this provider never runs kind-aws itself, and needs kind-compose only
// when a run asks for services.
package kindaws

import (
	"context"
	"embed"
	"fmt"
	"os"
	"path/filepath"

	"sigs.k8s.io/yaml"

	"github.com/blairham/k3s-provider/internal/run"
)

//go:embed pin/kind-compose.yml pin/kind-compose.lock
var pin embed.FS

// address is kind-aws's address in the plugin registry, as the pin's
// requires names it.
const address = "kind-compose/provider/kind-aws"

// Target installs services through kind-compose's kind-aws target.
type Target struct {
	// KindCompose is the kind-compose binary: a path, or a name on PATH.
	KindCompose string
	// Dir holds the run's project and kind-compose's state for it.
	Dir string
	// Dev is a kind-aws binary to run instead of the pinned release, as a
	// kind-compose dev override; empty runs the pin.
	Dev string
}

// ServicesInstall installs file's services into namespace of the cluster at
// kubeContext in kubeconfig, and waits until they are ready.
func (t Target) ServicesInstall(
	ctx context.Context, kubeconfig, kubeContext, namespace, file string, line func(string),
) error {
	env, err := t.write(kubeconfig, kubeContext, namespace, file)
	if err != nil {
		return err
	}
	return run.StreamIn(ctx, t.Dir, line, env, t.KindCompose, "up", "-d")
}

// write lays the project out in Dir and returns the environment
// kind-compose runs with.
func (t Target) write(kubeconfig, kubeContext, namespace, file string) ([]string, error) {
	if err := os.MkdirAll(t.Dir, 0o700); err != nil {
		return nil, err
	}
	requires, err := pin.ReadFile("pin/kind-compose.yml")
	if err != nil {
		return nil, err
	}
	lock, err := pin.ReadFile("pin/kind-compose.lock")
	if err != nil {
		return nil, err
	}
	services, err := adopting(file, kubeconfig, kubeContext, namespace)
	if err != nil {
		return nil, err
	}
	project := fmt.Sprintf("name: %s\ncompose: docker-compose.yml\ndefault: kind-aws\n"+
		"targets:\n  kind-aws:\n    provider: kind-aws\n    config: kind-aws.yml\n    namespace: %s\n",
		namespace, namespace)
	files := map[string][]byte{
		"kind-compose.yml":   append(append([]byte{}, requires...), project...),
		"kind-compose.lock":  lock,
		"kind-aws.yml":       services,
		"docker-compose.yml": []byte("services: {}\n"),
	}
	env := []string{"KIND_COMPOSE_STATE_DIR=" + filepath.Join(t.Dir, "state")}
	if t.Dev != "" {
		files["dev.yml"] = []byte(fmt.Sprintf("overrides:\n  %s: %q\n", address, t.Dev))
		env = append(env, "KIND_COMPOSE_DEV_OVERRIDES="+filepath.Join(t.Dir, "dev.yml"))
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(t.Dir, name), b, 0o600); err != nil {
			return nil, err
		}
	}
	return env, nil
}

// adopting is the services file with the run's cluster as its context:
// kind-aws then installs into it and creates nothing. Each podIdentity:
// entry's namespace becomes the run's, where the manifests' pods run: an
// entry's namespace is what the file means on EKS, and kind-aws names the
// entry's static keys and grants after it.
func adopting(file, kubeconfig, kubeContext, namespace string) ([]byte, error) {
	b, err := os.ReadFile(filepath.Clean(file))
	if err != nil {
		return nil, err
	}
	m := map[string]any{}
	if err := yaml.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	m["context"], m["kubeconfig"] = kubeContext, kubeconfig
	if entries, ok := m["podIdentity"].([]any); ok {
		for _, e := range entries {
			if entry, ok := e.(map[string]any); ok {
				entry["namespace"] = namespace
			}
		}
	}
	return yaml.Marshal(m)
}
