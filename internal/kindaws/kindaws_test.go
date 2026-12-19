// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kindaws

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPinnedRunsKindAWSThroughKindCompose(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "kind-aws")
	out := filepath.Join(t.TempDir(), "calls")
	fake := filepath.Join(t.TempDir(), "kind-compose")
	script := "#!/bin/sh\n{ pwd; echo \"$@\"; } > " + out + "\n"
	if err := os.WriteFile(fake, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	c, err := Pinned(dir, fake)
	if err != nil {
		t.Fatal(err)
	}
	if ierr := c.ServicesInstall(t.Context(), "/k", "ctx", "ns", "/f.yml", nil); ierr != nil {
		t.Fatal(ierr)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	resolved, _ := filepath.EvalSymlinks(dir)
	if len(lines) != 2 || (lines[0] != dir && lines[0] != resolved) {
		t.Fatalf("ran in %q, want %s", lines, dir)
	}
	want := "plugin exec kind-aws -- services install -context ctx -kubeconfig /k -namespace ns -f /f.yml"
	if lines[1] != want {
		t.Errorf("args = %q, want %q", lines[1], want)
	}
	for _, f := range []string{"kind-compose.yml", "kind-compose.lock"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("%s was not written: %v", f, err)
		}
	}
}

// Runs happen on every platform chaos-lab runs on, and kind-compose in CI
// refuses to add a platform to the lock, so the lock must already pin each.
func TestTheLockPinsEveryPlatform(t *testing.T) {
	b, err := pin.ReadFile("pin/kind-compose.lock")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"darwin/amd64", "darwin/arm64", "linux/amd64", "linux/arm64"} {
		if !strings.Contains(string(b), "      "+p+": sha256:") {
			t.Errorf("the lock pins no %s binary", p)
		}
	}
}
