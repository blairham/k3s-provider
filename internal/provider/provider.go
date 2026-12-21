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
// tears its runs down when chaos-lab goes away (Abandon), and a
// run whose provider died anyway is swept by the next Provision, list or
// teardown (Sweep). When chaos-lab shuts the provider down without tearing a
// run down, which it does only for -keep, the run is kept (Shutdown).
package provider

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/blairham/chaos-lab/pkg/chaos"
	sdk "github.com/blairham/chaos-lab/sdk/go/provider"
	"github.com/blairham/kind-compose-provider/pkg/chaosmesh"
	"github.com/blairham/kind-compose-provider/pkg/prometheus"
	"github.com/blairham/kind-compose-provider/pkg/services"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/clientcmd/api"

	"github.com/blairham/k3s-provider/internal/k3s"
	"github.com/blairham/k3s-provider/internal/kindaws"
	"github.com/blairham/k3s-provider/internal/kube"
	"github.com/blairham/k3s-provider/internal/kubeconfig"
	"github.com/blairham/k3s-provider/internal/registry"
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
	Start(ctx context.Context, s k3s.Spec, logf func(string)) (*k3s.Cluster, error)
	RemoveImages(ctx context.Context, names []string, prefix string) ([]string, error)
	Remove(ctx context.Context, runID string) ([]string, error)
	Objects(ctx context.Context) ([]k3s.Object, error)
}

// Kube is what Provision does inside the cluster; *kube.Client satisfies it.
type Kube interface {
	Clientset() kubernetes.Interface
	WaitAPI(ctx context.Context, timeout time.Duration) error
	EnsureNamespace(ctx context.Context, ns string, timeout time.Duration) error
	Apply(ctx context.Context, ns string, objs []*unstructured.Unstructured) error
	WaitWorkloads(ctx context.Context, ns string, timeout time.Duration) error
	WaitScraped(ctx context.Context, ns, svc, port string, timeout time.Duration) error
}

// KindAWS installs kind-aws's stand-ins; the CLI satisfies it, tests fake it.
type KindAWS interface {
	ServicesInstall(ctx context.Context, kubeconfig, kubeContext, namespace, file string, line func(string)) error
}

type realDocker struct{}

func (realDocker) Start(ctx context.Context, s k3s.Spec, logf func(string)) (*k3s.Cluster, error) {
	return k3s.Start(ctx, s, logf)
}

func (realDocker) RemoveImages(ctx context.Context, names []string, prefix string) ([]string, error) {
	return k3s.RemoveImages(ctx, names, prefix)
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
	// Helm's Go SDK (kind-compose-provider's chaosmesh.Ensure).
	InstallChaosMesh func(ctx context.Context, c chaosmesh.Cluster, o chaosmesh.Options) error
	// KindAWS makes the runner for a kind-aws binary; nil runs the real CLI.
	KindAWS func(bin string) KindAWS
	// KindCompose makes the runner for a kind-compose binary; nil runs the
	// real CLI.
	KindCompose func(bin string) KindCompose
	// StateDir holds each run's record and kubeconfig; CacheDir holds Helm's
	// chart cache, shared by every run.
	StateDir, CacheDir string
	Version            string

	life lifecycle
}

var (
	_ sdk.Provider = (*Provider)(nil)
	// sdk.Serve calls Abandon only on a provider that satisfies this.
	_ sdk.Abandoner = (*Provider)(nil)
)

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

// Info implements provider.Provider. chaos-mesh and container-usage are
// promised because every run's cluster gets Chaos Mesh and a Prometheus unless
// the options say not to; redis and kafka-admin because a run with the
// services option gets kind-aws's ElastiCache and MSK stand-ins. Info sees no
// options, so these are promises: chaos-lab's target detects what is really
// there.
func (p *Provider) Info(context.Context) (*sdk.Info, error) {
	return &sdk.Info{
		Name: Name, Version: p.Version, CanProvision: true,
		CapabilityNames: []string{chaos.CapChaosMesh, chaos.CapContainerUsage, chaos.CapRedis, chaos.CapKafkaAdmin},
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
	w, o, err := p.request(ctx, req)
	if err != nil {
		return nil, err
	}
	ctx, done, err := p.begin(ctx, runID)
	if err != nil {
		return nil, err
	}
	defer done()
	p.sweep(ctx, pr)
	rec := record{PID: os.Getpid()}
	if w.compose != nil {
		rec.Images = w.compose.images
	}
	// Before anything exists, so a failure from here on is torn down.
	if err = p.saveRecord(runID, rec); err != nil {
		return nil, fmt.Errorf("run record: %w", err)
	}
	cfg, err := p.start(ctx, runID, &rec, w, o, pr)
	if err != nil {
		return nil, err
	}
	w.registry = rec.Registry
	eps, err := p.deploy(ctx, cfg, runID, w, o, pr)
	if err != nil {
		return nil, err
	}
	name := k3s.Name(runID)
	pr.Step("cluster ready: context " + name + ", namespace " + runID)
	return describe(name, p.kubeconfigPath(runID), runID, eps, o), nil
}

// workload is what a run deploys: manifests, and a compose project or nil.
type workload struct {
	compose *composeProject
	// registry is where the project's built images are pushed, "" for none.
	registry string
	objs     []*unstructured.Unstructured
}

// needsRegistry reports whether the run builds images.
func (w workload) needsRegistry() bool { return w.compose != nil && w.compose.builds }

// request checks a provision request and reads what it names, before
// anything is created. A refusal leaves nothing in the state dir.
func (p *Provider) request(ctx context.Context, req *sdk.ProvisionRequest) (workload, options, error) {
	if err := checkRunID(req.GetRunId()); err != nil {
		return workload{}, options{}, status.Error(codes.InvalidArgument, err.Error())
	}
	w, o, err := p.read(ctx, req)
	if err != nil {
		// Only a rendered environment can be there yet.
		_ = os.Remove(p.runPath(req.GetRunId(), composeFile)) //nolint:errcheck // the refusal is the error to report
	}
	return w, o, err
}

// read is request, once the run id is known to be safe.
func (p *Provider) read(ctx context.Context, req *sdk.ProvisionRequest) (workload, options, error) {
	var w workload
	base := req.GetWorkDir()
	if base == "" {
		wd, err := os.Getwd()
		if err != nil {
			return w, options{}, err
		}
		base = wd
	}
	o, err := parseOptions(req.GetOptions(), base)
	if err != nil {
		return w, o, status.Error(codes.InvalidArgument, err.Error())
	}
	if err := p.checkServices(o); err != nil {
		return w, o, status.Error(codes.InvalidArgument, err.Error())
	}
	if w.compose, err = p.compose(ctx, req, &o, base); err != nil {
		return w, o, status.Error(codes.InvalidArgument, err.Error())
	}
	for _, f := range o.manifests {
		b, rerr := os.ReadFile(f) //nolint:gosec // a manifest the person running chaos-lab named
		if rerr != nil {
			return w, o, status.Errorf(codes.InvalidArgument, "manifest: %v", rerr)
		}
		d, derr := kube.Decode(b)
		if derr != nil {
			return w, o, status.Errorf(codes.InvalidArgument, "manifest %s: %v", f, derr)
		}
		w.objs = append(w.objs, d...)
	}
	return w, o, nil
}

// checkServices checks the services config and the kind-aws binary, so a run
// that cannot have its stand-ins is refused before its cluster exists.
func (p *Provider) checkServices(o options) error {
	if o.services == "" {
		return nil
	}
	if _, err := services.ReadConfig(o.services); err != nil {
		return err
	}
	if p.KindAWS != nil {
		return nil
	}
	if o.kindAWS != "" {
		if _, err := exec.LookPath(o.kindAWS); err != nil {
			return fmt.Errorf("provider option %s=%s: %w", optKindAWS, o.kindAWS, err)
		}
	}
	if _, err := exec.LookPath(o.kindCompose); err != nil {
		return fmt.Errorf(
			"provider option %s needs kind-compose v0.7.0 or later, which runs it through its kind-aws target: %w",
			optServices,
			err,
		)
	}
	return nil
}

// start starts the run's k3s, writes its kubeconfig and merges its context
// into the user's, and returns the run's kubeconfig. rec is the run's record,
// saved again with what starting added to it.
func (p *Provider) start(
	ctx context.Context, runID string, rec *record, w workload, o options, pr sdk.Progress,
) (*api.Config, error) {
	c, err := p.docker().Start(ctx, k3s.Spec{RunID: runID, Image: o.image, Registry: w.needsRegistry()}, pr.Step)
	if err != nil {
		return nil, err
	}
	p.hold(runID, c)
	rec.Registry = registryRef(runID, c.RegistryPort)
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
	rec.MergedInto = merged
	if err = p.saveRecord(runID, *rec); err != nil {
		return nil, fmt.Errorf("run record: %w", err)
	}
	pr.Step(fmt.Sprintf("context %s added to %s (the current context is unchanged)", name, merged))
	return cfg, nil
}

// deploy waits for the cluster, makes the run's namespace, installs the
// add-ons the options leave on and the stand-ins they ask for, and deploys w
// into the namespace. It returns the endpoints for the descriptor.
func (p *Provider) deploy(
	ctx context.Context, cfg *api.Config, runID string, w workload, o options, pr sdk.Progress,
) (map[string]string, error) {
	rc, err := clientcmd.NewDefaultClientConfig(*cfg, &clientcmd.ConfigOverrides{}).ClientConfig()
	if err != nil {
		return nil, err
	}
	kc, err := p.kube(rc)
	if err != nil {
		return nil, err
	}
	if werr := kc.WaitAPI(ctx, apiTimeout); werr != nil {
		return nil, werr
	}
	if nerr := kc.EnsureNamespace(ctx, runID, apiTimeout); nerr != nil {
		return nil, nerr
	}
	if w.needsRegistry() {
		// Waited for before the push, so it starts with the add-ons.
		if rerr := applyManifest(ctx, kc, registry.Namespace, registry.Manifest); rerr != nil {
			return nil, fmt.Errorf("registry: %w", rerr)
		}
	}
	if aerr := p.addons(ctx, kc, runID, o, pr); aerr != nil {
		return nil, aerr
	}
	eps := map[string]string{}
	if prom := promEndpointFor(o); prom != "" {
		eps[chaos.EndpointPrometheus] = prom
	}
	if o.services != "" {
		seps, serr := p.installServices(ctx, kc, runID, o, pr)
		if serr != nil {
			return nil, serr
		}
		maps.Copy(eps, seps)
	}
	if o.services != "" && len(w.objs) > 0 {
		f, sas, rerr := readServicesKeys(o.services)
		if rerr != nil {
			return nil, rerr
		}
		n, gerr := giveStaticKeys(w.objs, runID, f, sas)
		if gerr != nil {
			return nil, gerr
		}
		if n > 0 {
			pr.Step(fmt.Sprintf("static keys from %s for %d workload(s) running as a podIdentity entry's ServiceAccount",
				iamKeysSecret, n))
		}
	}
	if len(w.objs) > 0 {
		pr.Step(fmt.Sprintf("applying %d object(s) into namespace %s", len(w.objs), runID))
		if aerr := kc.Apply(ctx, runID, w.objs); aerr != nil {
			return nil, aerr
		}
		if werr := kc.WaitWorkloads(ctx, runID, workloadTimeout); werr != nil {
			return nil, werr
		}
	}
	if w.compose == nil {
		return eps, nil
	}
	if w.needsRegistry() {
		if rerr := kc.WaitWorkloads(ctx, registry.Namespace, workloadTimeout); rerr != nil {
			return nil, fmt.Errorf("registry: %w", rerr)
		}
	}
	return eps, p.deployCompose(ctx, runID, w.compose, w.registry, o, pr)
}

// applyManifest applies one of the provider's own manifests.
func applyManifest(ctx context.Context, kc Kube, ns string, manifest []byte) error {
	objs, err := kube.Decode(manifest)
	if err != nil {
		return err
	}
	return kc.Apply(ctx, ns, objs)
}

// installServices installs the services config's stand-ins into the run's
// namespace with kind-aws and returns chaos-lab's redis and kafka endpoints
// for them. On k3s kind-aws puts the AWS names in coredns-custom.
func (p *Provider) installServices(
	ctx context.Context, kc Kube, runID string, o options, pr sdk.Progress,
) (map[string]string, error) {
	cfg, err := services.ReadConfig(o.services)
	if err != nil {
		return nil, err
	}
	ka, err := p.kindAWS(o, runID)
	if err != nil {
		return nil, err
	}
	name := k3s.Name(runID)
	pr.Step(fmt.Sprintf("kind-compose up: kind-aws target on %s, namespace %s", name, runID))
	start := time.Now()
	if ierr := ka.ServicesInstall(ctx, p.kubeconfigPath(runID), name, runID, o.services,
		func(l string) { pr.Log("kind-aws", l) }); ierr != nil {
		return nil, ierr
	}
	in, err := services.ReadInstance(ctx, kc.Clientset(), runID)
	if err != nil {
		return nil, err
	}
	eps, err := services.Endpoints(cfg, in)
	if err != nil {
		return nil, err
	}
	pr.Step(fmt.Sprintf("kind-aws services ready in %s", time.Since(start).Round(time.Second)))
	return eps, nil
}

// addons installs Prometheus and Chaos Mesh, as the options say. Prometheus
// is applied first and waited for last, so it starts while Chaos Mesh does.
func (p *Provider) addons(ctx context.Context, kc Kube, runID string, o options, pr sdk.Progress) error {
	installProm := o.prometheus && o.promEndpoint == ""
	if installProm {
		if err := applyManifest(ctx, kc, prometheus.Namespace, prometheus.Manifest(owner)); err != nil {
			return fmt.Errorf("prometheus: %w", err)
		}
	}
	if o.chaosMesh {
		if err := p.chaosMesh(ctx, runID, o.chaosMeshVer, pr); err != nil {
			return err
		}
	}
	if !installProm {
		return nil
	}
	if err := kc.WaitWorkloads(ctx, prometheus.Namespace, workloadTimeout); err != nil {
		return fmt.Errorf("prometheus: %w", err)
	}
	if err := kc.WaitScraped(ctx, prometheus.Namespace, prometheus.Service, prometheus.Port, apiTimeout); err != nil {
		return err
	}
	pr.Step("Prometheus scraping the cluster: " + prometheus.Endpoint)
	return nil
}

// promEndpointFor is the Prometheus the descriptor names: the one the
// options name, else the one installed, else none.
func promEndpointFor(o options) string {
	if o.promEndpoint != "" || !o.prometheus {
		return o.promEndpoint
	}
	return prometheus.Endpoint
}

// chaosMesh installs the pinned Chaos Mesh, or version, into the run's
// cluster through the run's own kubeconfig.
func (p *Provider) chaosMesh(ctx context.Context, runID, version string, pr sdk.Progress) error {
	if version == "" {
		version = chaosmesh.DefaultVersion
	}
	install := p.InstallChaosMesh
	if install == nil {
		install = func(ctx context.Context, c chaosmesh.Cluster, o chaosmesh.Options) error {
			_, err := chaosmesh.Ensure(ctx, c, o)
			return err
		}
	}
	pr.Step("installing Chaos Mesh " + version)
	start := time.Now()
	c := chaosmesh.Cluster{Kubeconfig: p.kubeconfigPath(runID), Context: k3s.Name(runID)}
	if err := install(ctx, c, chaosMeshOptions(version, filepath.Join(p.CacheDir, "helm"))); err != nil {
		return err
	}
	pr.Step(fmt.Sprintf("Chaos Mesh %s ready in %s", version, time.Since(start).Round(time.Second)))
	return nil
}

// k3sContainerd is k3s's containerd socket. It is not containerd's default,
// so a chaos-daemon left at the chart's default finds no runtime and cannot
// reach a container to kill or stress.
const k3sContainerd = "/run/k3s/containerd/containerd.sock"

// owner labels what the provider applies (the shared Prometheus manifest).
const owner = "k3s-provider"

// chaosMeshOptions are a run's Chaos Mesh install: k3s's containerd, and one
// controller where the chart runs three for availability (a run's cluster is
// one node, and lives minutes). The daemon goes on every node: there is one.
func chaosMeshOptions(version, cacheDir string) chaosmesh.Options {
	return chaosmesh.Options{
		Version: version, CacheDir: cacheDir, SocketPath: k3sContainerd, ControllerReplicas: 1,
		Daemon: chaosmesh.DaemonEverywhere,
	}
}

// describe is the environment chaos-lab gets.
func describe(name, kubeconfigPath, ns string, eps map[string]string, o options) *sdk.Environment {
	if _, given := eps["kafka"]; !given && len(o.kafkaBrokers) > 0 {
		eps = maps.Clone(eps)
		if eps == nil {
			eps = map[string]string{}
		}
		eps["kafka"] = rigKafka(ns, o.kafkaBrokers)
	}
	env := &sdk.Environment{
		KubeContext: name,
		Kubeconfig:  kubeconfigPath,
		Namespace:   ns,
		Label:       "k3s " + name,
		Endpoints:   eps,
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
			HttpTls:      c.httpTLS,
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
		images, ierr := p.docker().RemoveImages(ctx, rec.Images, rec.Registry)
		for _, i := range images {
			pr.Step("removed image " + i)
		}
		if ierr != nil {
			errs = append(errs, ierr)
		}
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

// kindAWS installs a run's services: kind-compose's kind-aws target, at the
// release internal/kindaws pins, or the kind-aws option's binary as a dev
// override of it. Its project is the run's, removed with the run's record.
func (p *Provider) kindAWS(o options, runID string) (KindAWS, error) {
	if p.KindAWS != nil {
		return p.KindAWS(o.kindAWS), nil
	}
	dev := ""
	if o.kindAWS != "" {
		var err error
		if dev, err = exec.LookPath(o.kindAWS); err != nil {
			return nil, err
		}
		if dev, err = filepath.Abs(dev); err != nil {
			return nil, err
		}
	}
	return kindaws.Target{KindCompose: o.kindCompose, Dir: p.runPath(runID, kindAWSProject), Dev: dev}, nil
}

// rigKafkaPort is the port a rig's brokers are bootstrapped at. The rig names
// no Kafka port, so it is Kafka's own default, which the image a scenario
// declares listens on unless it is told otherwise.
const rigKafkaPort = 9092

// rigKafka is the kafka endpoint for a rig's brokers: each one's Service in the
// run's namespace, which chaos-lab reaches by port-forward.
func rigKafka(namespace string, brokers []string) string {
	addrs := make([]string, len(brokers))
	for i, b := range brokers {
		addrs[i] = fmt.Sprintf("%s/%s:%d", namespace, b, rigKafkaPort)
	}
	return strings.Join(addrs, ",")
}
