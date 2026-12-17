// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package k3s

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/moby/moby/client"
)

// The environment the docker CLI reads to find its daemon.
const (
	envDockerHost    = "DOCKER_HOST"
	envDockerContext = "DOCKER_CONTEXT"
	envDockerConfig  = "DOCKER_CONFIG"
)

// newClient connects to the docker daemon the docker CLI would use:
// DOCKER_HOST (with DOCKER_TLS_VERIFY and DOCKER_CERT_PATH) when it is set,
// else the endpoint of the CLI's current context (DOCKER_CONTEXT, else
// config.json's currentContext), which is how colima, OrbStack and Rancher
// Desktop are usually selected, else the default socket.
func newClient() (*client.Client, error) {
	opts := []client.Opt{client.FromEnv}
	if os.Getenv(envDockerHost) == "" {
		host, err := cliContextHost()
		if err != nil {
			return nil, fmt.Errorf("docker: %w", err)
		}
		if host != "" {
			opts = append(opts, client.WithHost(host))
		}
	}
	cli, err := client.New(opts...)
	if err != nil {
		return nil, fmt.Errorf("docker: %w", err)
	}
	return cli, nil
}

// cliContextHost is the docker endpoint of the CLI's current context, or ""
// for the default context.
func cliContextHost() (string, error) {
	dir := os.Getenv(envDockerConfig)
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".docker")
	}
	return contextHost(dir)
}

// contextHost is the docker endpoint of the CLI's current context in
// configDir, or "" for the default context (which is DOCKER_HOST or the
// default socket).
func contextHost(configDir string) (string, error) {
	name := os.Getenv(envDockerContext)
	if name == "" {
		b, err := os.ReadFile(filepath.Join(configDir, "config.json")) //nolint:gosec // the docker CLI's own config
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		if err != nil {
			return "", err
		}
		var cfg struct {
			CurrentContext string `json:"currentContext"`
		}
		if err := json.Unmarshal(b, &cfg); err != nil {
			return "", fmt.Errorf("docker config: %w", err)
		}
		name = cfg.CurrentContext
	}
	if name == "" || name == "default" {
		return "", nil
	}
	sum := sha256.Sum256([]byte(name))
	path := filepath.Join(configDir, "contexts", "meta", hex.EncodeToString(sum[:]), "meta.json")
	b, err := os.ReadFile(path) //nolint:gosec // the docker CLI's own context store
	if err != nil {
		return "", fmt.Errorf("docker context %q: %w", name, err)
	}
	var meta struct {
		Endpoints struct {
			Docker struct {
				Host string `json:"Host"`
			} `json:"docker"`
		} `json:"Endpoints"`
	}
	if err := json.Unmarshal(b, &meta); err != nil {
		return "", fmt.Errorf("docker context %q: %w", name, err)
	}
	if meta.Endpoints.Docker.Host == "" {
		return "", fmt.Errorf("docker context %q has no docker endpoint", name)
	}
	return meta.Endpoints.Docker.Host, nil
}
