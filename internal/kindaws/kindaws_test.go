// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kindaws

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServicesGoThroughKindComposesKindAWSTarget(t *testing.T) {
	for _, dev := range []string{"", "/opt/kind-aws"} {
		dir := filepath.Join(t.TempDir(), "run.kind-aws")
		out := filepath.Join(t.TempDir(), "calls")
		fake := filepath.Join(t.TempDir(), "kind-compose")
		script := "#!/bin/sh\n{ pwd; echo \"$@\"; echo \"$KIND_COMPOSE_STATE_DIR\"; echo \"$KIND_COMPOSE_DEV_OVERRIDES\"; } > " + out + "\n"
		if err := os.WriteFile(fake, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		svc := filepath.Join(t.TempDir(), "aws.yml")
		if err := os.WriteFile(
			svc,
			[]byte(
				"s3:\n  buckets: [b]\npodIdentity:\n  - {namespace: app, serviceAccount: api, roleArn: arn:aws:iam::0:role/api}\n",
			),
			0o600,
		); err != nil {
			t.Fatal(err)
		}
		tg := Target{KindCompose: fake, Dir: dir, Dev: dev}
		if err := tg.ServicesInstall(t.Context(), "/k", "ctx", "run-1", svc, nil); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(out)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
		resolved, _ := filepath.EvalSymlinks(dir)
		if len(lines) != 4 || (lines[0] != dir && lines[0] != resolved) || lines[1] != "up -d" ||
			lines[2] != filepath.Join(dir, "state") {
			t.Fatalf("ran %q, want up -d in %s with its state there", lines, dir)
		}
		if want := map[bool]string{true: "", false: filepath.Join(dir, "dev.yml")}[dev == ""]; lines[3] != want {
			t.Errorf("dev overrides = %q, want %q", lines[3], want)
		}
		read := func(name string) string {
			b, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
		if kc := read("kind-compose.yml"); !strings.Contains(kc, "provider: kind-aws") ||
			!strings.Contains(kc, "namespace: run-1") || !strings.Contains(kc, "kind-compose/provider/kind-aws:") {
			t.Errorf("kind-compose.yml:\n%s", kc)
		}
		if ka := read("kind-aws.yml"); !strings.Contains(ka, "context: ctx") || !strings.Contains(ka, "kubeconfig: /k") ||
			!strings.Contains(
				ka,
				"buckets:",
			) || !strings.Contains(ka, "namespace: run-1") || strings.Contains(ka, "namespace: app") {
			t.Errorf("kind-aws.yml does not adopt the run's cluster with the services:\n%s", ka)
		}
		if dev != "" && !strings.Contains(read("dev.yml"), "kind-compose/provider/kind-aws: \"/opt/kind-aws\"") {
			t.Errorf("dev.yml:\n%s", read("dev.yml"))
		}
		_ = read("kind-compose.lock")
		_ = read("docker-compose.yml")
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
