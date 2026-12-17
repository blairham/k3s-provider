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
	"runtime"
	"strings"
)

// The environment testcontainers reads.
const (
	envDockerHost     = "DOCKER_HOST"
	envSocketOverride = "TESTCONTAINERS_DOCKER_SOCKET_OVERRIDE"
	envDockerContext  = "DOCKER_CONTEXT"
	envDockerConfig   = "DOCKER_CONFIG"
)

// UseDockerCLIContext points testcontainers at the docker daemon the docker
// CLI uses, and returns its host ("" when nothing was set).
//
// testcontainers finds the daemon from DOCKER_HOST, its own properties file
// or /var/run/docker.sock, but not from the docker CLI's current context,
// which is how colima, OrbStack and Rancher Desktop are usually selected. So
// when neither DOCKER_HOST nor a testcontainers properties file says where
// the daemon is, this sets DOCKER_HOST from the current context. On macOS
// every one of those daemons runs in a VM where its socket is
// /var/run/docker.sock, which is what the reaper container must mount, so
// the socket override is set to that unless it is set already.
func UseDockerCLIContext() (string, error) {
	if os.Getenv(envDockerHost) != "" {
		return "", nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	if _, serr := os.Stat(filepath.Join(home, ".testcontainers.properties")); serr == nil {
		return "", nil
	}
	host, err := contextHost(dockerConfigDir(home))
	if err != nil || host == "" {
		return "", err
	}
	if serr := os.Setenv(envDockerHost, host); serr != nil {
		return "", serr
	}
	if runtime.GOOS == "darwin" && strings.HasPrefix(host, "unix://") && os.Getenv(envSocketOverride) == "" {
		if serr := os.Setenv(envSocketOverride, "/var/run/docker.sock"); serr != nil {
			return "", serr
		}
	}
	return host, nil
}

func dockerConfigDir(home string) string {
	if d := os.Getenv(envDockerConfig); d != "" {
		return d
	}
	return filepath.Join(home, ".docker")
}

// contextHost is the docker endpoint of the CLI's current context, or ""
// for the default context (which is DOCKER_HOST or the default socket).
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
