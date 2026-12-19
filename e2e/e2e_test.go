// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/tools/clientcmd"
)

// userKubeconfig is the sandboxed "user's" kubeconfig: a context of its own,
// current, which a run must neither change nor leave anything beside.
const userKubeconfig = `apiVersion: v1
kind: Config
clusters:
- cluster: {server: "https://example.invalid"}
  name: mine
contexts:
- context: {cluster: mine, user: mine}
  name: mine
current-context: mine
users:
- name: mine
  user: {token: t}
`

var runIDRe = regexp.MustCompile(`tearing down environment (chaos-[a-z0-9]+)`)

// inPlace is chaos-lab's evidence that the hard kill went through Chaos Mesh:
// a container kill restarts the pods in place, where the grace-0 delete
// chaos-lab falls back to without it replaces them.
var inPlace = regexp.MustCompile(`kill evidence: [1-9][0-9]* restarted in place, 0 replaced`)

// TestNothingToNothing runs chaos-lab's HardKillRecovery twice, and its
// CPUStressStaysReady, RedisRoundTrip and KafkaRoundTrip (the last two against
// kind-aws's ElastiCache and MSK stand-ins), DeclaredEnvironmentRecovery, and
// HardKillRecovery against a compose project whose image is built for the run,
// in container mode, each against a k3s cluster of
// its own with Chaos Mesh and Prometheus in it, and checks that each run
// passed (a skip is not a pass), killed through Chaos Mesh, and left nothing:
// no container, network or volume, no context, no state.
func TestNothingToNothing(t *testing.T) {
	root, provider := os.Getenv("E2E_CHAOS_LAB_ROOT"), os.Getenv("E2E_PROVIDER")
	if root == "" || provider == "" {
		t.Skip("E2E_CHAOS_LAB_ROOT and E2E_PROVIDER are unset; run `make e2e`")
	}
	// kind-compose also runs the kind-aws the provider pins.
	for _, bin := range []string{"kind-compose"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Fatalf("the scenarios need %s on PATH: %v", bin, err)
		}
	}
	dir := t.TempDir()
	kc := filepath.Join(dir, "kubeconfig")
	if err := os.WriteFile(kc, []byte(userKubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", kc)
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(dir, "cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(dir, "data")) // kind-compose's plugin cache

	// chaos-lab finds the provider as k3s-provider on PATH.
	bin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(provider, filepath.Join(bin, "k3s-provider")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	manifest, err := filepath.Abs(filepath.Join("testdata", "web.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	services, err := filepath.Abs(filepath.Join("testdata", "services.yml"))
	if err != nil {
		t.Fatal(err)
	}
	project, err := filepath.Abs(filepath.Join("testdata", "built", "compose.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(dir, "chaos-lab.yaml")
	if err := os.WriteFile(cfg, fmt.Appendf(nil, `default-mode: container
modes:
  container:
    provider: k3s
    options:
      manifest: %s
      component.web: app=web
      workload.web: Deployment/web
      http-port.web: "80"
      ready-path.web: /
  built: # /built is only in the image the run builds
    provider: k3s
    options:
      file: %s
      http-port.web: "80"
      ready-path.web: /built
`, manifest, project), 0o600); err != nil {
		t.Fatal(err)
	}

	volumesBefore := dangling(t)
	var runs []string
	for i, args := range [][]string{ // the mode, the scenario, and its own flags
		{"container", "HardKillRecovery", "--set", "component=web"},
		{"container", "HardKillRecovery", "--set", "component=web"},
		{"container", "CPUStressStaysReady", "--set", "component=web"},
		{"container", "RedisRoundTrip", "-mode-opt", "services=" + services},
		{"container", "KafkaRoundTrip", "-mode-opt", "services=" + services},
		{"container", "DeclaredEnvironmentRecovery"},
		{"built", "HardKillRecovery", "--set", "component=web"},
	} {
		mode, scenario := args[0], args[1]
		out := chaosLab(t, root, append([]string{
			"run", "-mode", mode, "-config", cfg, "-no-history", "-s", scenario,
		}, args[2:]...)...)
		m := runIDRe.FindStringSubmatch(out)
		if m == nil {
			t.Fatalf("run %d: no run id in the output", i+1)
		}
		runs = append(runs, m[1])
		if scenario == "HardKillRecovery" && !inPlace.MatchString(out) {
			t.Errorf("run %d (%s): the pods were not restarted in place, so the kill did not go through Chaos Mesh", i+1, m[1])
		}
		if left := leftovers(t, m[1], kc, volumesBefore); len(left) > 0 {
			t.Errorf("run %d (%s) left: %s", i+1, m[1], strings.Join(left, "; "))
		}
	}
	if runs[0] == runs[1] {
		t.Errorf("both runs had id %s", runs[0])
	}
}

func chaosLab(t *testing.T, root string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(
		ctx,
		filepath.Join(root, "build", "chaos-lab"),
		args...,
	) //nolint:gosec // the test's own binary
	cmd.Env = append(os.Environ(), "CHAOS_LAB_PLUGIN_DIR="+filepath.Join(root, "bin", "plugins"))
	var b bytes.Buffer
	cmd.Stdout, cmd.Stderr = &b, &b
	err := cmd.Run()
	t.Logf("chaos-lab %s:\n%s", strings.Join(args, " "), b.String())
	if err != nil {
		t.Fatalf("chaos-lab: %v", err)
	}
	if !strings.Contains(b.String(), "PASS") {
		t.Fatal("chaos-lab exited 0 without a PASS")
	}
	return b.String()
}

// leftovers lists what run runID left: docker objects with its label, images named after it, new
// dangling volumes, kubeconfig entries other than the user's own, a changed
// current context, and provider state.
func leftovers(t *testing.T, runID, kc string, volumesBefore []string) []string {
	t.Helper()
	var left []string
	label := "label=io.github.blairham.k3s-provider.run=" + runID
	for _, kind := range [][]string{{"ps", "-a", "-q"}, {"network", "ls", "-q"}} {
		args := append(slices.Clone(kind), "--filter", label)
		if ids := docker(t, args...); len(ids) > 0 {
			left = append(left, fmt.Sprintf("docker %s: %v", kind[0], ids))
		}
	}
	for _, img := range docker(t, "images", "--format", "{{.Repository}}:{{.Tag}}") {
		if strings.Contains(img, runID) {
			left = append(left, "image "+img)
		}
	}
	for _, v := range dangling(t) {
		if !slices.Contains(volumesBefore, v) {
			left = append(left, "dangling volume "+v)
		}
	}
	cfg, err := clientcmd.LoadFromFile(kc)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.CurrentContext != "mine" {
		left = append(left, "current context changed to "+cfg.CurrentContext)
	}
	if len(cfg.Contexts) != 1 || len(cfg.Clusters) != 1 || len(cfg.AuthInfos) != 1 {
		left = append(left, fmt.Sprintf("kubeconfig entries: %d contexts, %d clusters, %d users",
			len(cfg.Contexts), len(cfg.Clusters), len(cfg.AuthInfos)))
	}
	if files, _ := os.ReadDir(filepath.Join(os.Getenv("XDG_STATE_HOME"), "k3s-provider", "runs")); len(files) > 0 {
		left = append(left, fmt.Sprintf("%d state file(s)", len(files)))
	}
	return left
}

func dangling(t *testing.T) []string {
	t.Helper()
	return docker(t, "volume", "ls", "-q", "--filter", "dangling=true")
}

func docker(t *testing.T, args ...string) []string {
	t.Helper()
	out, err := exec.Command("docker", args...).Output() //nolint:gosec // fixed docker queries
	if err != nil {
		t.Fatalf("docker %v: %v", args, err)
	}
	return strings.Fields(string(out))
}
