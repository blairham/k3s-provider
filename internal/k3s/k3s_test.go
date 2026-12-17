// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package k3s

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/moby/moby/api/types/network"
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

func TestDockerHostWinsOverTheContext(t *testing.T) {
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	t.Setenv("DOCKER_HOST", "tcp://example.invalid:2375")
	t.Setenv("DOCKER_CONTEXT", "gone") // would be an error if it were read
	cli, err := newClient()
	if err != nil {
		t.Fatal(err)
	}
	if h := cli.DaemonHost(); h != "tcp://example.invalid:2375" {
		t.Errorf("DaemonHost() = %q", h)
	}
}

func TestTheCurrentContextIsTheDaemon(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("DOCKER_CONFIG", dir)
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("DOCKER_CONTEXT", "")
	sum := sha256.Sum256([]byte("colima"))
	meta := filepath.Join(dir, "contexts", "meta", hex.EncodeToString(sum[:]), "meta.json")
	if err := os.MkdirAll(filepath.Dir(meta), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(meta, []byte(`{"Endpoints":{"docker":{"Host":"unix:///x/colima.sock"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(`{"currentContext":"colima"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cli, err := newClient()
	if err != nil {
		t.Fatal(err)
	}
	if h := cli.DaemonHost(); h != "unix:///x/colima.sock" {
		t.Errorf("DaemonHost() = %q", h)
	}
}

// startWrapper runs the entrypoint wrapper around `sleep 60` in place of
// k3s, with its stdin a pipe the test holds, as the attach connection is.
func startWrapper(t *testing.T) (io.WriteCloser, chan error) {
	t.Helper()
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep")
	}
	cmd := exec.Command("/bin/sh", "-c", wrapper(sleep), "k3s-provider", "60") //nolint:gosec // the test's own script
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-exited
	})
	return in, done
}

func TestWrapperStopsTheServerAtEndOfStdin(t *testing.T) {
	in, done := startWrapper(t)
	if _, err := io.WriteString(in, "anything else\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		t.Fatalf("exited on a line that is not %q: %v", KeepLine, err)
	case <-time.After(300 * time.Millisecond):
	}
	_ = in.Close()
	select {
	case err := <-done:
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			t.Fatalf("exit: %v, want killed by SIGTERM", err)
		}
		if ws, ok := ee.Sys().(syscall.WaitStatus); !ok || ws.Signal() != syscall.SIGTERM {
			t.Fatalf("exit: %v, want killed by SIGTERM", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the server still runs 10s after its stdin closed")
	}
}

func TestWrapperKeepsTheServerAfterKeep(t *testing.T) {
	in, done := startWrapper(t)
	if _, err := io.WriteString(in, KeepLine+"\n"); err != nil {
		t.Fatal(err)
	}
	_ = in.Close()
	select {
	case err := <-done:
		t.Fatalf("exited after %q: %v", KeepLine, err)
	case <-time.After(time.Second):
	}
}

func TestReleaseAndKeep(t *testing.T) {
	var nilCluster *Cluster
	nilCluster.Release()
	if err := nilCluster.Keep(); err != nil {
		t.Fatal(err)
	}
	w := &recorder{}
	c := &Cluster{Stdin: w}
	if err := c.Keep(); err != nil || w.String() != KeepLine+"\n" || w.closed != 1 {
		t.Fatalf("Keep: %v, wrote %q, closed %d", err, w.String(), w.closed)
	}
}

type recorder struct {
	strings.Builder
	closed int
}

func (r *recorder) Close() error {
	r.closed++
	return nil
}

func TestLabelsNameTheOwner(t *testing.T) {
	l := Labels("chaos-a")
	if l[LabelRun] != "chaos-a" || l[LabelManaged] != "true" || l[LabelPID] != strconv.Itoa(os.Getpid()) {
		t.Fatalf("labels %v", l)
	}
	if o := object("network", "n", l); o.PID != os.Getpid() || o.RunID != "chaos-a" || o.Host != l[LabelHost] {
		t.Fatalf("object %+v", o)
	}
}

// Only the run's own names go: a name matches whole, at any tag, and a prefix
// only up to its slash. The empty prefix matches nothing.
func TestRunTags(t *testing.T) {
	tags := []string{
		"chaos-a-web:latest", "chaos-a-web2:latest", "127.0.0.1:5001/chaos-a/chaos-a-web:kc-1",
		"127.0.0.1:5001/chaos-ab/x:1", "nginx:latest",
	}
	want := []string{"chaos-a-web:latest", "127.0.0.1:5001/chaos-a/chaos-a-web:kc-1"}
	if got := runTags(tags, []string{"chaos-a-web"}, "127.0.0.1:5001/chaos-a"); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := runTags(tags, nil, ""); got != nil {
		t.Errorf("nothing named: %q", got)
	}
}

// A registry's port is published on 127.0.0.1, and only when asked for.
func TestRegistryPort(t *testing.T) {
	ip := netip.MustParseAddr("10.213.1.2")
	if n := len(createOptions("n", "i", ip, 1, 0, nil).HostConfig.PortBindings); n != 1 {
		t.Errorf("%d ports published without a registry, want the API's alone", n)
	}
	b := createOptions("n", "i", ip, 1, 4100, nil).HostConfig.PortBindings[network.MustParsePort("5000/tcp")]
	if len(b) != 1 || b[0].HostPort != "4100" || b[0].HostIP.String() != "127.0.0.1" {
		t.Errorf("registry port bound as %v", b)
	}
	if r := registries(4100); !strings.Contains(r, `"127.0.0.1:4100":`) || !strings.Contains(r, "http://127.0.0.1:5000") {
		t.Errorf("registries.yaml:\n%s", r)
	}
}
