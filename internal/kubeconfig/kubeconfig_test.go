// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kubeconfig

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"k8s.io/client-go/tools/clientcmd"
)

const k3s = `apiVersion: v1
kind: Config
clusters:
- cluster: {server: "https://127.0.0.1:6443", certificate-authority-data: Q0E=}
  name: default
contexts:
- context: {cluster: default, user: default}
  name: default
current-context: default
users:
- name: default
  user: {token: t}
`

func TestMergeAndRemoveLeaveTheRestAlone(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	t.Setenv("KUBECONFIG", path)
	t.Setenv("HOME", dir)
	// No kubeconfig at all yet: Merge creates it; Remove leaves it with no
	// current context, as before.
	cfg, err := ForRun([]byte(k3s), "run-a", "https://127.0.0.1:1234")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Clusters["run-a"].Server != "https://127.0.0.1:1234" || cfg.CurrentContext != "run-a" {
		t.Fatalf("ForRun: %+v", cfg)
	}
	file, err := Merge(cfg, "run-a")
	if err != nil {
		t.Fatal(err)
	}
	if file != path {
		t.Errorf("merged into %s, want %s", file, path)
	}
	got, err := clientcmd.LoadFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.CurrentContext != "" || got.Contexts["run-a"] == nil {
		t.Errorf("after merge: current %q, contexts %v", got.CurrentContext, got.Contexts)
	}
	if _, merr := Merge(cfg, "run-a"); !errors.Is(merr, ErrExists) {
		t.Errorf("merging twice: %v, want ErrExists", merr)
	}
	for range 2 {
		if rerr := Remove("run-a", file); rerr != nil {
			t.Fatal(rerr)
		}
	}
	got, err = clientcmd.LoadFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Contexts)+len(got.Clusters)+len(got.AuthInfos) != 0 {
		t.Errorf("left behind: %v %v %v", got.Contexts, got.Clusters, got.AuthInfos)
	}
}

func TestRemoveClearsTheCurrentContextOnlyWhenItIsTheRuns(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config")
	t.Setenv("KUBECONFIG", path)
	cfg, err := ForRun([]byte(k3s), "run-b", "https://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	// A person switched to the run's context while it was up.
	if werr := Write(path, cfg); werr != nil {
		t.Fatal(werr)
	}
	if rerr := Remove("run-b", ""); rerr != nil {
		t.Fatal(rerr)
	}
	got, err := clientcmd.LoadFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.CurrentContext != "" {
		t.Errorf("current context %q names a context that is gone", got.CurrentContext)
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("mode: %v %v", fi, err)
	}
}
