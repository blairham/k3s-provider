// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"sync"
	"syscall"
	"time"

	sdk "github.com/blairham/chaos-lab/sdk/go/provider"

	"github.com/blairham/k3s-provider/internal/k3s"
)

// abandonTimeout bounds how long Abandon waits for a Provision in flight,
// and each Teardown after it.
const abandonTimeout = 30 * time.Second

// errEnding refuses a Provision once the process is on its way out.
var errEnding = errors.New("k3s-provider is shutting down")

// lifecycle is the provider process's runs: the ones it holds attached, the
// Provisions in flight, and whether it is ending.
type lifecycle struct {
	stop     chan struct{}
	held     map[string]*k3s.Cluster
	inflight sync.WaitGroup
	once     sync.Once
	mu       sync.Mutex
	ending   bool
}

func (l *lifecycle) init() {
	l.once.Do(func() {
		l.stop = make(chan struct{})
		l.held = map[string]*k3s.Cluster{}
	})
}

// begin registers a Provision of runID, before anything is created, and
// returns its context, canceled by Abandon too, and the func that ends it.
func (p *Provider) begin(ctx context.Context, runID string) (context.Context, func(), error) {
	l := &p.life
	l.init()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ending {
		return ctx, nil, errEnding
	}
	if _, ok := l.held[runID]; !ok {
		l.held[runID] = nil
	}
	l.inflight.Add(1)
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		select {
		case <-l.stop:
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, func() {
		cancel()
		l.inflight.Done()
	}, nil
}

// hold keeps a started cluster attached until Teardown, Shutdown or exit.
func (p *Provider) hold(runID string, c *k3s.Cluster) {
	l := &p.life
	l.init()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.held[runID] = c
}

// release forgets runID and returns its cluster, nil when this process did
// not start it.
func (p *Provider) release(runID string) *k3s.Cluster {
	l := &p.life
	l.init()
	l.mu.Lock()
	defer l.mu.Unlock()
	c := l.held[runID]
	delete(l.held, runID)
	return c
}

// holds reports whether this process started runID and has not torn it
// down.
func (p *Provider) holds(runID string) bool {
	l := &p.life
	l.init()
	l.mu.Lock()
	defer l.mu.Unlock()
	_, ok := l.held[runID]
	return ok
}

// end marks the process as ending, once, and returns the runs it still
// holds; ok is false if it was already ending.
func (p *Provider) end() (map[string]*k3s.Cluster, bool) {
	l := &p.life
	l.init()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.ending {
		return nil, false
	}
	l.ending = true
	held := l.held
	l.held = map[string]*k3s.Cluster{}
	return held, true
}

// Shutdown is for when chaos-lab shut the provider down (go-plugin's Serve
// returned). chaos-lab tears every run down before that, unless it was run
// with -keep, so a run still held is kept: the wrapper is told to stop
// watching its stdin, so the cluster outlives this process, and its record
// says so, so no sweep removes it. `k3s-provider teardown <run id>` does.
func (p *Provider) Shutdown() []string {
	held, ok := p.end()
	if !ok {
		return nil
	}
	var kept []string
	for id, c := range held {
		if c == nil {
			continue // it never started; its leftovers are a sweep's
		}
		if err := c.Keep(); err != nil {
			continue
		}
		rec, err := p.loadRecord(id)
		if err != nil || rec == nil {
			rec = &record{}
		}
		rec.Kept = true
		if err := p.saveRecord(id, *rec); err != nil {
			continue
		}
		kept = append(kept, id)
	}
	sort.Strings(kept)
	return kept
}

// Abandon is for when chaos-lab went away without shutting the provider
// down (it was killed): it cancels any Provision in flight, waits for it,
// and tears down every run this process holds, as chaos-lab would have.
func (p *Provider) Abandon() []string {
	l := &p.life
	l.init()
	held, ok := p.end()
	if !ok {
		return nil
	}
	close(l.stop)
	waited := make(chan struct{})
	go func() {
		l.inflight.Wait()
		close(waited)
	}()
	select {
	case <-waited:
	case <-time.After(abandonTimeout):
	}
	// A Provision that was cut short may have started its cluster since end.
	for id, c := range p.drain() {
		held[id] = c
	}
	var gone []string
	for id, c := range held {
		ctx, cancel := context.WithTimeout(context.Background(), abandonTimeout)
		p.hold(id, c)
		if err := p.Teardown(ctx, &sdk.TeardownRequest{RunId: id}, nopProgress{}); err == nil {
			gone = append(gone, id)
		}
		cancel()
	}
	sort.Strings(gone)
	return gone
}

// drain empties the held runs and returns them.
func (p *Provider) drain() map[string]*k3s.Cluster {
	l := &p.life
	l.mu.Lock()
	defer l.mu.Unlock()
	held := l.held
	l.held = map[string]*k3s.Cluster{}
	return held
}

// WatchParent calls gone once this process's parent (chaos-lab, through
// go-plugin) has exited, which it sees as the parent pid changing (the
// process is re-parented to init, launchd or a subreaper). It returns at
// once, without calling gone, if the process was already an orphan.
func WatchParent(interval time.Duration, gone func()) {
	ppid := os.Getppid()
	if ppid <= 1 {
		return
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for range t.C {
		if os.Getppid() != ppid {
			gone()
			return
		}
	}
}

// Sweep tears down every run that nobody owns any more: its provider
// process is dead, it was not kept, and its container is not running. A run
// that is alive (its owner's pid is, or its container runs) or kept, or
// whose owner is unknown or on another host, is never touched. It returns
// the run ids it tore down.
func (p *Provider) Sweep(ctx context.Context, pr sdk.Progress) ([]string, error) {
	objs, err := p.docker().Objects(ctx)
	if err != nil {
		return nil, err
	}
	recs, err := p.records()
	if err != nil {
		return nil, err
	}
	runs := sweepStates(objs, recs)
	ids := make([]string, 0, len(runs))
	for id := range runs {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var swept []string
	var errs []error
	for _, id := range ids {
		if !p.orphan(id, runs[id]) {
			continue
		}
		if err := p.Teardown(ctx, &sdk.TeardownRequest{RunId: id}, pr); err != nil {
			errs = append(errs, fmt.Errorf("sweep %s: %w", id, err))
			continue
		}
		swept = append(swept, id)
	}
	return swept, errors.Join(errs...)
}

// sweepState is what a sweep knows about one run.
type sweepState struct {
	rec              *record
	pids             []int
	running, foreign bool
}

// sweepStates gathers the docker objects and records by run id.
func sweepStates(objs []k3s.Object, recs map[string]record) map[string]*sweepState {
	host, _ := os.Hostname() //nolint:errcheck // "" matches no label: nothing docker-only is swept
	runs := map[string]*sweepState{}
	get := func(id string) *sweepState {
		s := runs[id]
		if s == nil {
			s = &sweepState{}
			runs[id] = s
		}
		return s
	}
	for _, o := range objs {
		if checkRunID(o.RunID) != nil {
			continue
		}
		s := get(o.RunID)
		s.running = s.running || o.Running
		s.foreign = s.foreign || host == "" || o.Host != host
		s.pids = append(s.pids, o.PID)
	}
	for id, r := range recs {
		s := get(id)
		s.rec = &r
		s.pids = append(s.pids, r.PID)
	}
	return runs
}

// orphan decides whether run id is nobody's.
func (p *Provider) orphan(id string, s *sweepState) bool {
	switch {
	case s.running, p.holds(id):
		return false
	case s.rec != nil && s.rec.Kept:
		return false
	case s.rec == nil && s.foreign:
		return false
	}
	return !anyAliveOrUnknown(s.pids)
}

// sweep is Sweep for Provision: what it could not do is reported, never an
// error of the run's.
func (p *Provider) sweep(ctx context.Context, pr sdk.Progress) {
	swept, err := p.Sweep(ctx, pr)
	for _, id := range swept {
		pr.Step("swept run " + id + ": its provider is gone")
	}
	if err != nil {
		pr.Step("sweep: " + err.Error())
	}
}

// anyAliveOrUnknown is true if a pid is 0 (owner unknown) or alive.
func anyAliveOrUnknown(pids []int) bool {
	for _, pid := range pids {
		if pid <= 0 || alive(pid) {
			return true
		}
	}
	return false
}

// alive reports whether pid is a live process. EPERM means it is, and is
// somebody else's. Kill(0) and Kill(-n) would signal process groups, so a
// pid below 1 is not a process.
func alive(pid int) bool {
	if pid < 1 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

type nopProgress struct{}

func (nopProgress) Step(string)        {}
func (nopProgress) Log(string, string) {}
