// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kc

import (
	"os"
	"path/filepath"
	"testing"
)

// config is `kind-compose config` for a project whose app runs as data-sync,
// as kind-compose v0.9.0 prints it. Its JSON form has no x-kind-compose.
const config = `name: p
services:
  app:
    environment:
      AWS_REGION: us-west-2
    image: nginx
    x-kind-compose:
      serviceAccount: data-sync
  web:
    build:
      context: /x
`

// configJSON is the same, as `kind-compose config --format json` prints it.
const configJSON = `{"name":"p","services":{"app":{"environment":{"AWS_REGION":"us-west-2"},"image":"nginx"},` +
	`"web":{"build":{"context":"/x"}}}}`

// Model reads a service's environment and x-kind-compose, and what it builds.
func TestModelReadsTheExtensions(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "kind-compose")
	script := "#!/bin/sh\n" +
		"case \"$*\" in *'--project-name p config') cat '" + filepath.Join(dir, "config.yaml") + "' ;; " +
		"*'--project-name p config --format json') echo '" + configJSON + "' ;; " +
		"*) echo \"unexpected: $*\" >&2; exit 2 ;; esac\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil { //nolint:gosec // a test's stub, run by it
		t.Fatal(err)
	}
	m, err := CLI{Bin: bin}.Model(t.Context(), Project{Name: "p", Files: []string{"compose.yaml"}})
	if err != nil {
		t.Fatal(err)
	}
	app := m.Services["app"]
	if app.Ext["serviceAccount"] != "data-sync" || app.Environment["AWS_REGION"] != "us-west-2" {
		t.Errorf("app = %+v", app)
	}
	if b := m.Built(); len(b) != 1 || b["web"] != "" {
		t.Errorf("built %v, want web", b)
	}
}
