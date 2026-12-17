// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package provider is chaos-lab's k3s provider, behind its container run
// mode: Provision starts Kubernetes in one container (k3s) for the run,
// applies the manifests the options name into a namespace named after the
// run, and describes it; Teardown removes the container, its network and
// volumes, and the run's kube context.
//
// A run does not outlive its provider unless chaos-lab asked for that: the
// container stops when this process exits (see package k3s), the process
// tears its runs down when chaos-lab goes away (WatchParent, Abandon), and a
// run whose provider died anyway is swept by the next Provision, list or
// teardown (Sweep). When chaos-lab shuts the provider down without tearing a
// run down, which it does only for -keep, the run is kept (Shutdown).
package provider

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/blairham/chaos-lab/pkg/chaos"
	sdk "github.com/blairham/chaos-lab/sdk/go/provider"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/clientcmd/api"

	"github.com/blairham/k3s-provider/internal/chaosmesh"
	"github.com/blairham/k3s-provider/internal/k3s"
	"github.com/blairham/k3s-provider/internal/kube"
	"github.com/blairham/k3s-provider/internal/kubeconfig"
)

// Name is the provider's name: chaos-lab runs it as `-provider k3s`.
const Name = "k3s"

const (
	apiTimeout      = 3 * time.Minute
	workloadTimeout = 5 * time.Minute
)

// Docker starts and removes a run's k3s container; k3s's functions satisfy
// it, tests fake it.
type Docker interface {
	Start(ctx context.Context, runID, image string, logf func(string)) (*k3s.Cluster, error)
	Remove(ctx context.Context, runID string) ([]string, error)
	Objects(ctx context.Context) ([]k3s.Object, error)
}

// Kube is what Provision does inside the cluster; *kube.Client satisfies it.
type Kube interface {
	WaitAPI(ctx context.Context, timeout time.Duration) error
	EnsureNamespace(ctx context.Context, ns string, timeout time.Duration) error
	Apply(ctx context.Context, ns string, objs []*unstructured.Unstructured) error
	WaitWorkloads(ctx context.Context, ns string, timeout time.Duration) error
}

type realDocker struct{}

func (realDocker) Start(ctx context.Context, runID, image string, logf func(string)) (*k3s.Cluster, error) {
	return k3s.Start(ctx, runID, image, logf)
}

func (realDocker) Remove(ctx context.Context, runID string) ([]string, error) {
	return k3s.Remove(ctx, runID)
}

func (realDocker) Objects(ctx context.Context) ([]k3s.Object, error) {
	return k3s.Objects(ctx)
}

// Provider implements chaos-lab's provider.Provider.
type Provider struct {
	// Docker runs the containers; nil uses the docker host.
	Docker Docker
	// Kube reaches a cluster; nil uses client-go.
	Kube func(*rest.Config) (Kube, error)
	// InstallChaosMesh installs Chaos Mesh into a run's cluster; nil uses
	// Helm's Go SDK.
	InstallChaosMesh func(ctx context.Context, c chaosmesh.Cluster, version, cacheDir string) error
	// StateDir holds each run's record and kubeconfig; CacheDir holds Helm's
	// chart cache, shared by every run.
	StateDir, CacheDir string
	Version            string

	life lifecycle
}

var _ sdk.Provider = (*Provider)(nil)

// New returns a Provider with its state under $XDG_STATE_HOME (else
// ~/.local/state)/k3s-provider and its cache under $XDG_CACHE_HOME (else the
// platform's user cache dir)/k3s-provider.
func New(version string) (*Provider, error) {
	dir, err := StateDir()
	if err != nil {
		return nil, err
	}
	cache := os.Getenv("XDG_CACHE_HOME")
	if cache == "" {
		if cache, err = os.UserCacheDir(); err != nil {
			return nil, err
		}
	}
	return &Provider{StateDir: dir, CacheDir: filepath.Join(cache, "k3s-provider"), Version: version}, nil
}

// StateDir is where the provider keeps its run records.
func StateDir() (string, error) {
	state := os.Getenv("XDG_STATE_HOME")
	if state == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		state = filepath.Join(home, ".local", "state")
	}
	return filepath.Join(state, "k3s-provider"), nil
}

func (p *Provider) docker() Docker {
	if p.Docker != nil {
		return p.Docker
	}
	return realDocker{}
}

func (p *Provider) kube(rc *rest.Config) (Kube, error) {
	if p.Kube != nil {
		return p.Kube(rc)
	}
	c, err := kube.New(rc)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// Info implements provider.Provider. chaos-mesh is promised because every
// run's cluster gets it unless chaos-mesh=false; Info sees no options, so it
// is a promise: chaos-lab's target detects what is really there.
func (p *Provider) Info(context.Context) (*sdk.Info, error) {
	return &sdk.Info{
		Name: Name, Version: p.Version, CanProvision: true,
		CapabilityNames: []string{chaos.CapChaosMesh},
	}, nil
}

// Attach implements provider.Provider: every k3s environment is a run's own.
func (p *Provider) Attach(context.Context, map[string]string) (*sdk.Environment, error) {
	return nil, fmt.Errorf("attach: %w; provision a run instead", sdk.ErrNotSupported)
}

// Provision implements provider.Provider.
func (p *Provider) Provision(
	ctx context.Context,
	req *sdk.ProvisionRequest,
	pr sdk.Progress,
) (*sdk.Environment, error) {
	runID := req.GetRunId()
	o, objs, err := p.request(req)
	if err != nil {
		return nil, err
	}
	ctx, done, err := p.begin(ctx, runID)
	if err != nil {
		return nil, err
	}
	defer done()
	p.sweep(ctx, pr)
	// Before anything exists, so a failure from here on is torn down.
	if err = p.saveRecord(runID, record{PID: os.Getpid()}); err != nil {
		return nil, fmt.Errorf("run record: %w", err)
	}
	cfg, err := p.start(ctx, runID, o.image, pr)
	if err != nil {
		return nil, err
	}
	if derr := p.deploy(ctx, cfg, runID, objs, o, pr); derr != nil {
		return nil, derr
	}
	name := k3s.Name(runID)
	pr.Step("cluster ready: context " + name + ", namespace " + runID)
	return describe(name, p.kubeconfigPath(runID), runID, o), nil
}

// request checks a provision request and reads what it names, before
// anything is created.
func (p *Provider) request(req *sdk.ProvisionRequest) (options, []*unstructured.Unstructured, error) {
	if err := checkRunID(req.GetRunId()); err != nil {
		return options{}, nil, status.Error(codes.InvalidArgument, err.Error())
	}
	base := req.GetWorkDir()
	if base == "" {
		wd, err := os.Getwd()
		if err != nil {
			return options{}, nil, err
		}
		base = wd
	}
	o, err := parseOptions(req.GetOptions(), base)
	if err != nil {
		return o, nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if len(req.GetEnvironmentFiles()) > 0 || len(req.GetRig().GetComponents()) > 0 {
		return o, nil, status.Error(codes.Unimplemented,
			"k3s-provider does not deploy a scenario's environment files or declared environment yet; "+
				"name manifests with -provider-opt manifest=<file> and the components with component.<name>=<selector>")
	}
	var objs []*unstructured.Unstructured
	for _, f := range o.manifests {
		b, rerr := os.ReadFile(f) //nolint:gosec // a manifest the person running chaos-lab named
		if rerr != nil {
			return o, nil, status.Errorf(codes.InvalidArgument, "manifest: %v", rerr)
		}
		d, derr := kube.Decode(b)
		if derr != nil {
			return o, nil, status.Errorf(codes.InvalidArgument, "manifest %s: %v", f, derr)
		}
		objs = append(objs, d...)
	}
	return o, objs, nil
}

// start starts the run's k3s, writes its kubeconfig and merges its context
// into the user's, and returns the run's kubeconfig.
func (p *Provider) start(ctx context.Context, runID, image string, pr sdk.Progress) (*api.Config, error) {
	c, err := p.docker().Start(ctx, runID, image, pr.Step)
	if err != nil {
		return nil, err
	}
	p.hold(runID, c)
	name := k3s.Name(runID)
	cfg, err := kubeconfig.ForRun(c.Kubeconfig, name, c.Server())
	if err != nil {
		return nil, err
	}
	if err = kubeconfig.Write(p.kubeconfigPath(runID), cfg); err != nil {
		return nil, fmt.Errorf("write the run's kubeconfig: %w", err)
	}
	merged, err := kubeconfig.Merge(cfg, name)
	if err != nil {
		return nil, err
	}
	if err = p.saveRecord(runID, record{MergedInto: merged, PID: os.Getpid()}); err != nil {
		return nil, fmt.Errorf("run record: %w", err)
	}
	pr.Step(fmt.Sprintf("context %s added to %s (the current context is unchanged)", name, merged))
	return cfg, nil
}

// deploy waits for the cluster, makes the run's namespace, installs Chaos
// Mesh unless the options say not to, and applies objs into the namespace.
func (p *Provider) deploy(
	ctx context.Context, cfg *api.Config, runID string, objs []*unstructured.Unstructured, o options,
	pr sdk.Progress,
) error {
	rc, err := clientcmd.NewDefaultClientConfig(*cfg, &clientcmd.ConfigOverrides{}).ClientConfig()
	if err != nil {
		return err
	}
	kc, err := p.kube(rc)
	if err != nil {
		return err
	}
	if werr := kc.WaitAPI(ctx, apiTimeout); werr != nil {
		return werr
	}
	if nerr := kc.EnsureNamespace(ctx, runID, apiTimeout); nerr != nil {
		return nerr
	}
	if o.chaosMesh {
		if cerr := p.chaosMesh(ctx, runID, o.chaosMeshVer, pr); cerr != nil {
			return cerr
		}
	}
	if len(objs) == 0 {
		return nil
	}
	pr.Step(fmt.Sprintf("applying %d object(s) into namespace %s", len(objs), runID))
	if aerr := kc.Apply(ctx, runID, objs); aerr != nil {
		return aerr
	}
	return kc.WaitWorkloads(ctx, runID, workloadTimeout)
}

// chaosMesh installs the pinned Chaos Mesh, or version, into the run's
// cluster through the run's own kubeconfig.
func (p *Provider) chaosMesh(ctx context.Context, runID, version string, pr sdk.Progress) error {
	if version == "" {
		version = chaosmesh.DefaultVersion
	}
	install := p.InstallChaosMesh
	if install == nil {
		install = chaosmesh.Install
	}
	pr.Step("installing Chaos Mesh " + version)
	start := time.Now()
	c := chaosmesh.Cluster{Kubeconfig: p.kubeconfigPath(runID), Context: k3s.Name(runID)}
	if err := install(ctx, c, version, filepath.Join(p.CacheDir, "helm")); err != nil {
		return err
	}
	pr.Step(fmt.Sprintf("Chaos Mesh %s ready in %s", version, time.Since(start).Round(time.Second)))
	return nil
}

// describe is the environment chaos-lab gets.
func describe(name, kubeconfigPath, ns string, o options) *sdk.Environment {
	env := &sdk.Environment{
		KubeContext: name,
		Kubeconfig:  kubeconfigPath,
		Namespace:   ns,
		Label:       "k3s " + name,
		Components:  map[string]*sdk.Component{},
	}
	for n, c := range o.components {
		env.Components[n] = &sdk.Component{
			Selector:     c.selector,
			WorkloadKind: c.workloadKind,
			WorkloadName: c.workloadName,
			HttpPort:     c.httpPort,
			Container:    c.container,
			ReadyPath:    c.readyPath,
		}
	}
	return env
}

// Teardown implements provider.Provider. It removes whatever carries the
// run's label and the run's context, whether or not Provision got that far,
// and is a no-op the second time.
func (p *Provider) Teardown(ctx context.Context, req *sdk.TeardownRequest, pr sdk.Progress) error {
	runID := req.GetRunId()
	if err := checkRunID(runID); err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	rec, err := p.loadRecord(runID)
	if err != nil {
		return err
	}
	var errs []error
	held := p.release(runID)
	removed, err := p.docker().Remove(ctx, runID)
	// Only now: closing the attachment stops k3s, and AutoRemove would race
	// the removal above.
	held.Release()
	for _, r := range removed {
		pr.Step("removed " + r)
	}
	if err != nil {
		errs = append(errs, err)
	}
	file := ""
	if rec != nil {
		file = rec.MergedInto
	}
	if err := kubeconfig.Remove(k3s.Name(runID), file); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		// Keep the record: the next Teardown knows where to look.
		return errors.Join(errs...)
	}
	return p.dropRecord(runID)
}
