// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"testing"

	"github.com/blairham/chaos-lab/pkg/chaos"
	"github.com/blairham/kind-compose-provider/pkg/chaosmesh"

	"github.com/blairham/k3s-provider/internal/k3s"
)

func provision(t *testing.T, p *Provider, runID string) {
	t.Helper()
	if _, err := p.Provision(context.Background(), &chaos.ProvisionRequest{RunId: runID}, &steps{}); err != nil {
		t.Fatal(err)
	}
}

func TestTeardownStopsTheAttachedCluster(t *testing.T) {
	sandbox(t)
	d := &fakeDocker{}
	p := newProvider(t, d, &fakeKube{})
	provision(t, p, "chaos-t")
	if err := p.Teardown(context.Background(), &chaos.TeardownRequest{RunId: "chaos-t"}, &steps{}); err != nil {
		t.Fatal(err)
	}
	if in := d.stdin["chaos-t"]; in.closed != 1 || in.Len() != 0 {
		t.Errorf("stdin closed %d times, wrote %q; want closed once, nothing written", in.closed, in.String())
	}
}

// chaos-lab shuts the provider down without a Teardown only for -keep.
func TestShutdownKeepsWhatWasNotTornDown(t *testing.T) {
	sandbox(t)
	d := &fakeDocker{}
	p := newProvider(t, d, &fakeKube{})
	provision(t, p, "chaos-kept")
	provision(t, p, "chaos-done")
	if err := p.Teardown(context.Background(), &chaos.TeardownRequest{RunId: "chaos-done"}, &steps{}); err != nil {
		t.Fatal(err)
	}
	if kept := p.Shutdown(); !reflect.DeepEqual(kept, []string{"chaos-kept"}) {
		t.Fatalf("kept %v", kept)
	}
	if in := d.stdin["chaos-kept"]; in.String() != k3s.KeepLine+"\n" || in.closed != 1 {
		t.Errorf("wrote %q, closed %d; want the keep line, then closed", in.String(), in.closed)
	}
	rec, err := p.loadRecord("chaos-kept")
	if err != nil || rec == nil || !rec.Kept {
		t.Fatalf("record %+v, %v; want kept", rec, err)
	}
	// Another process's sweep leaves it, though its provider is gone.
	rec.PID = deadPID(t)
	if err := p.saveRecord("chaos-kept", *rec); err != nil {
		t.Fatal(err)
	}
	other := newProvider(t, d, &fakeKube{})
	if swept, err := other.Sweep(context.Background(), &steps{}); err != nil || len(swept) != 0 {
		t.Fatalf("swept %v, %v", swept, err)
	}
	// And Abandon after Shutdown does nothing: the process is already ending.
	removed := len(d.removed)
	if p.Abandon(context.Background()); len(d.removed) != removed {
		t.Errorf("Abandon after Shutdown tore down %v", d.removed[removed:])
	}
}

// chaos-lab killed: the provider tears down what it holds and takes no more.
func TestAbandonTearsDownWhatItHolds(t *testing.T) {
	sandbox(t)
	d := &fakeDocker{}
	p := newProvider(t, d, &fakeKube{})
	provision(t, p, "chaos-a")
	p.Abandon(context.Background())
	if !reflect.DeepEqual(d.removed, []string{"chaos-a"}) || d.stdin["chaos-a"].closed != 1 {
		t.Errorf("removed %v, stdin closed %d", d.removed, d.stdin["chaos-a"].closed)
	}
	if rec, _ := p.loadRecord("chaos-a"); rec != nil {
		t.Errorf("record left: %+v", rec)
	}
	_, err := p.Provision(context.Background(), &chaos.ProvisionRequest{RunId: "chaos-b"}, &steps{})
	if !errors.Is(err, errEnding) {
		t.Errorf("Provision after Abandon: %v", err)
	}
	if p.Shutdown() != nil {
		t.Error("Shutdown after Abandon kept something")
	}
}

// provisioning starts a Provision that gets as far as Chaos Mesh, with its
// cluster up, and stays there until until(its context) returns. The channel
// gets Provision's error.
func provisioning(t *testing.T, p *Provider, runID string, until func(context.Context)) <-chan error {
	t.Helper()
	at, done := make(chan struct{}), make(chan error, 1)
	p.InstallChaosMesh = func(ctx context.Context, _ chaosmesh.Cluster, _ chaosmesh.Options) error {
		close(at)
		until(ctx)
		return context.Canceled
	}
	go func() {
		_, err := p.Provision(context.Background(), &chaos.ProvisionRequest{RunId: runID}, &steps{})
		done <- err
	}()
	select {
	case <-at:
	case err := <-done:
		t.Fatalf("Provision ended early: %v", err)
	}
	return done
}

// chaos-lab killed mid-Provision: Abandon cancels it, and tears its cluster
// down only once it has returned.
func TestAbandonCancelsAProvisionInFlight(t *testing.T) {
	sandbox(t)
	d := &fakeDocker{}
	p := newProvider(t, d, &fakeKube{})
	removedWhileRunning := false
	done := provisioning(t, p, "chaos-mid", func(ctx context.Context) {
		<-ctx.Done()
		removedWhileRunning = len(d.removed) > 0
	})
	p.Abandon(context.Background())
	if err := <-done; err == nil {
		t.Error("the Provision succeeded")
	}
	if removedWhileRunning || !reflect.DeepEqual(d.removed, []string{"chaos-mid"}) {
		t.Errorf("removed %v (before Provision returned: %v)", d.removed, removedWhileRunning)
	}
}

// Abandon has only the SDK's ctx: a Provision that does not return is not
// waited for past it, and its run is torn down all the same.
func TestAbandonEndsWithItsContext(t *testing.T) {
	sandbox(t)
	d := &fakeDocker{}
	p := newProvider(t, d, &fakeKube{})
	release := make(chan struct{})
	done := provisioning(t, p, "chaos-stuck", func(context.Context) { <-release })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p.Abandon(ctx)
	removed := slices.Clone(d.removed)
	close(release)
	<-done
	if !reflect.DeepEqual(removed, []string{"chaos-stuck"}) {
		t.Errorf("removed %v", removed)
	}
}

// deadPID is the pid of a process that has exited.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Skip("no true")
	}
	return cmd.Process.Pid
}

func TestSweepRemovesOnlyRunsNobodyOwns(t *testing.T) {
	sandbox(t)
	host, _ := os.Hostname()
	dead, live := deadPID(t), os.Getpid()
	d := &fakeDocker{objects: []k3s.Object{
		// Docker only (no record here): ours and dead, swept.
		{Kind: "network", RunID: "chaos-orphan", PID: dead, Host: host},
		// Its container still runs (attached, or kept elsewhere): left.
		{Kind: "network", RunID: "chaos-running", PID: dead, Host: host},
		{Kind: "container", RunID: "chaos-running", PID: dead, Host: host, Running: true},
		// Another machine's pid: left.
		{Kind: "network", RunID: "chaos-foreign", PID: dead, Host: host + "-elsewhere"},
		// No pid label: owner unknown, left.
		{Kind: "network", RunID: "chaos-unknown", Host: host},
		// A live provider's: left.
		{Kind: "network", RunID: "chaos-live", PID: live, Host: host},
	}}
	p := newProvider(t, d, &fakeKube{})
	for id, r := range map[string]record{
		"chaos-rec-dead": {PID: dead},
		"chaos-rec-kept": {PID: dead, Kept: true},
		"chaos-rec-live": {PID: live},
		"chaos-rec-old":  {},
	} {
		if err := p.saveRecord(id, r); err != nil {
			t.Fatal(err)
		}
	}
	swept, err := p.Sweep(context.Background(), &steps{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"chaos-orphan", "chaos-rec-dead"}
	if !reflect.DeepEqual(swept, want) || !reflect.DeepEqual(d.removed, want) {
		t.Errorf("swept %v, removed %v; want %v", swept, d.removed, want)
	}
	if rec, _ := p.loadRecord("chaos-rec-dead"); rec != nil {
		t.Error("the swept run's record is still there")
	}
	for _, id := range []string{"chaos-rec-kept", "chaos-rec-live", "chaos-rec-old"} {
		if rec, _ := p.loadRecord(id); rec == nil {
			t.Errorf("%s's record was removed", id)
		}
	}
}
