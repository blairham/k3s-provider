// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package k3s

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestImageIsPinnedByDigest(t *testing.T) {
	if !strings.HasPrefix(Image, "rancher/k3s:") || !strings.Contains(Image, "@sha256:") {
		t.Fatalf("Image %q: want rancher/k3s at a tag and digest", Image)
	}
}

func TestServerIsTheFixedHostPort(t *testing.T) {
	if got := (&Cluster{HostPort: 40001}).Server(); got != "https://127.0.0.1:40001" {
		t.Fatalf("Server() = %q", got)
	}
	if Name("chaos-a") != "k3s-provider-chaos-a" {
		t.Fatalf("Name = %q", Name("chaos-a"))
	}
}

func TestFreePort(t *testing.T) {
	p, err := freePort(t.Context())
	if err != nil || p <= 0 || p > 65535 {
		t.Fatalf("freePort() = %d, %v", p, err)
	}
}

func TestContextHostReadsTheCLIsCurrentContext(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DOCKER_CONTEXT", "")
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// No config at all: the default context, nothing to set.
	if h, err := contextHost(dir); err != nil || h != "" {
		t.Fatalf("no config: %q, %v", h, err)
	}
	write(filepath.Join(dir, "config.json"), `{"currentContext": "colima"}`)
	sum := sha256.Sum256([]byte("colima"))
	write(filepath.Join(dir, "contexts", "meta", hex.EncodeToString(sum[:]), "meta.json"),
		`{"Name":"colima","Endpoints":{"docker":{"Host":"unix:///x/colima.sock"}}}`)
	if h, err := contextHost(dir); err != nil || h != "unix:///x/colima.sock" {
		t.Fatalf("colima: %q, %v", h, err)
	}
	// DOCKER_CONTEXT wins over the config, as it does for the CLI.
	t.Setenv("DOCKER_CONTEXT", "default")
	if h, err := contextHost(dir); err != nil || h != "" {
		t.Fatalf("DOCKER_CONTEXT=default: %q, %v", h, err)
	}
	t.Setenv("DOCKER_CONTEXT", "gone")
	if _, err := contextHost(dir); err == nil {
		t.Fatal("a context with no metadata: want an error")
	}
}

func TestDockerHostIsNeverOverridden(t *testing.T) {
	t.Setenv("DOCKER_HOST", "tcp://example.invalid:2375")
	t.Setenv("DOCKER_CONTEXT", "colima")
	if h, err := UseDockerCLIContext(); err != nil || h != "" || os.Getenv("DOCKER_HOST") != "tcp://example.invalid:2375" {
		t.Fatalf("UseDockerCLIContext() = %q, %v; DOCKER_HOST %q", h, err, os.Getenv("DOCKER_HOST"))
	}
}
