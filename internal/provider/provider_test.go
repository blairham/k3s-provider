// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/blairham/chaos-lab/pkg/chaos"
	"github.com/blairham/kind-compose-provider/pkg/chaosmesh"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/blairham/k3s-provider/internal/k3s"
)

// k3sKubeconfig is the shape k3s writes to /etc/rancher/k3s/k3s.yaml.
const k3sKubeconfig = `apiVersion: v1
kind: Config
clusters:
- cluster:
    certificate-authority-data: Q0E=
    server: https://127.0.0.1:6443
  name: default
contexts:
- context:
    cluster: default
    user: default
  name: default
current-context: default
users:
- name: default
  user:
    client-certificate-data: Q0VSVA==
    client-key-data: S0VZ
`

// The user's kubeconfig before a run: a context of their own, current.
const userKubeconfig = `apiVersion: v1
kind: Config
clusters:
- cluster:
    server: https://example.invalid
  name: mine
contexts:
- context:
    cluster: mine
    user: mine
  name: mine
current-context: mine
users:
- name: mine
  user:
    token: t
`

type fakeDocker struct {
	startErr error
	started  []string
	removed  []string
	images   []string // each RemoveImages with something to remove: "<names> <prefix>"
	objects  []k3s.Object
	stdin    map[string]*stdinRec
}

// stdinRec stands in for the attachment to a run's wrapper.
type stdinRec struct {
	strings.Builder
	closed int
}

func (r *stdinRec) Close() error {
	r.closed++
	return nil
}

func (f *fakeDocker) RemoveImages(_ context.Context, names []string, prefix string) ([]string, error) {
	if len(names) > 0 || prefix != "" {
		f.images = append(f.images, strings.Join(names, ",")+" "+prefix)
	}
	return names, nil
}

func (f *fakeDocker) Start(_ context.Context, s k3s.Spec, _ func(string)) (*k3s.Cluster, error) {
	runID := s.RunID
	f.started = append(f.started, runID)
	if f.startErr != nil {
		return nil, f.startErr
	}
	if f.stdin == nil {
		f.stdin = map[string]*stdinRec{}
	}
	f.stdin[runID] = &stdinRec{}
	reg := 0
	if s.Registry {
		reg = 41235
	}
	return &k3s.Cluster{
		RegistryPort: reg,
		Name:         k3s.Name(runID), HostPort: 41234, Kubeconfig: []byte(k3sKubeconfig), Stdin: f.stdin[runID],
	}, nil
}

func (f *fakeDocker) Objects(context.Context) ([]k3s.Object, error) { return f.objects, nil }

func (f *fakeDocker) Remove(_ context.Context, runID string) ([]string, error) {
	f.removed = append(f.removed, runID)
	return []string{"container " + k3s.Name(runID)}, nil
}

type fakeKube struct {
	chaosMeshErr error
	cs           *fake.Clientset
	ns           string
	host         string
	applied      []*unstructured.Unstructured
	// chaosMesh records each install: "<context> <version> <cache dir's parent>".
	chaosMesh []string
	// scraped records each Prometheus waited for; prometheus, what was
	// applied for it.
	scraped    []string
	prometheus []*unstructured.Unstructured
}

func (f *fakeKube) Clientset() kubernetes.Interface { return f.cs }

func (f *fakeKube) WaitAPI(context.Context, time.Duration) error { return nil }

func (f *fakeKube) EnsureNamespace(_ context.Context, ns string, _ time.Duration) error {
	f.ns = ns
	return nil
}

func (f *fakeKube) Apply(_ context.Context, ns string, objs []*unstructured.Unstructured) error {
	if ns == "monitoring" {
		f.prometheus = append(f.prometheus, objs...)
		return nil
	}
	f.applied = append(f.applied, objs...)
	return nil
}

func (f *fakeKube) WaitScraped(_ context.Context, ns, svc, port string, _ time.Duration) error {
	f.scraped = append(f.scraped, ns+"/"+svc+":"+port)
	return nil
}

func (f *fakeKube) WaitWorkloads(context.Context, string, time.Duration) error { return nil }

type steps struct{ lines []string }

func (s *steps) Step(t string)      { s.lines = append(s.lines, t) }
func (s *steps) Log(_, line string) { s.lines = append(s.lines, line) }

// sandbox points every user path at a temp dir, so a test never touches the
// real kubeconfig or state, and returns the kubeconfig path.
func sandbox(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	kc := filepath.Join(dir, "kubeconfig")
	if err := os.WriteFile(kc, []byte(userKubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBECONFIG", kc)
	t.Setenv("HOME", dir)
	t.Setenv("XDG_STATE_HOME", filepath.Join(dir, "state"))
	return kc
}

func newProvider(t *testing.T, d *fakeDocker, k *fakeKube) *Provider {
	t.Helper()
	p, err := New("test")
	if err != nil {
		t.Fatal(err)
	}
	p.Docker = d
	p.Kube = func(rc *rest.Config) (Kube, error) {
		k.host = rc.Host
		return k, nil
	}
	p.InstallChaosMesh = func(_ context.Context, c chaosmesh.Cluster, o chaosmesh.Options) error {
		k.chaosMesh = append(k.chaosMesh, c.Context+" "+o.Version+" "+filepath.Base(filepath.Dir(o.CacheDir)))
		return k.chaosMeshErr
	}
	return p
}

const manifest = `apiVersion: apps/v1
kind: Deployment
metadata: {name: web}
spec:
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec: {containers: [{name: web, image: nginx}]}
---
apiVersion: v1
kind: Service
metadata: {name: web}
spec: {selector: {app: web}, ports: [{port: 80}]}
`

func TestProvisionDescribesTheRunAndKeepsTheCurrentContext(t *testing.T) {
	kcPath := sandbox(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "web.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	d, k := &fakeDocker{}, &fakeKube{}
	p := newProvider(t, d, k)

	env, err := p.Provision(context.Background(), &chaos.ProvisionRequest{
		RunId:   "chaos-abc",
		WorkDir: dir,
		Options: map[string]string{
			"manifest":       "web.yaml",
			"component.web":  "app=web",
			"workload.web":   "Deployment/web",
			"http-port.web":  "80",
			"ready-path.web": "/",
		},
	}, &steps{})
	if err != nil {
		t.Fatal(err)
	}
	if env.GetKubeContext() != "k3s-provider-chaos-abc" || env.GetNamespace() != "chaos-abc" {
		t.Errorf("context %q namespace %q", env.GetKubeContext(), env.GetNamespace())
	}
	web := env.GetComponents()["web"]
	if !reflect.DeepEqual(web.GetSelector(), map[string]string{"app": "web"}) ||
		web.GetWorkloadKind() != "Deployment" || web.GetWorkloadName() != "web" ||
		web.GetHttpPort() != 80 || web.GetReadyPath() != "/" {
		t.Errorf("web = %v", web)
	}
	if k.ns != "chaos-abc" || len(k.applied) != 2 || k.host != "https://127.0.0.1:41234" {
		t.Errorf("namespace %q, applied %d, host %q", k.ns, len(k.applied), k.host)
	}
	// Chaos Mesh, pinned, into the run's own context, with the provider's
	// own Helm cache.
	want := []string{"k3s-provider-chaos-abc " + chaosmesh.DefaultVersion + " k3s-provider"}
	if !reflect.DeepEqual(k.chaosMesh, want) {
		t.Errorf("chaos mesh installs %q, want %q", k.chaosMesh, want)
	}

	// The run's own kubeconfig, which the descriptor names.
	own, err := clientcmd.LoadFromFile(env.GetKubeconfig())
	if err != nil {
		t.Fatal(err)
	}
	if own.CurrentContext != "k3s-provider-chaos-abc" ||
		own.Clusters["k3s-provider-chaos-abc"].Server != "https://127.0.0.1:41234" {
		t.Errorf("run kubeconfig: current %q, clusters %v", own.CurrentContext, own.Clusters)
	}
	if fi, _ := os.Stat(env.GetKubeconfig()); fi.Mode().Perm() != 0o600 {
		t.Errorf("run kubeconfig mode %v, want 0600", fi.Mode().Perm())
	}

	// The user's: the context added, the current one untouched.
	user, err := clientcmd.LoadFromFile(kcPath)
	if err != nil {
		t.Fatal(err)
	}
	if user.CurrentContext != "mine" || user.Contexts["k3s-provider-chaos-abc"] == nil || user.Contexts["mine"] == nil {
		t.Errorf("user kubeconfig: current %q, contexts %v", user.CurrentContext, user.Contexts)
	}

	// Teardown takes out exactly what Provision put in, and again is a no-op.
	for i := range 2 {
		if terr := p.Teardown(context.Background(), &chaos.TeardownRequest{RunId: "chaos-abc"}, &steps{}); terr != nil {
			t.Fatalf("teardown %d: %v", i+1, terr)
		}
	}
	after, err := clientcmd.LoadFromFile(kcPath)
	if err != nil {
		t.Fatal(err)
	}
	if after.CurrentContext != "mine" || len(after.Contexts) != 1 || len(after.Clusters) != 1 ||
		len(after.AuthInfos) != 1 {
		t.Errorf("after teardown: current %q, contexts %v, clusters %v, users %v",
			after.CurrentContext, after.Contexts, after.Clusters, after.AuthInfos)
	}
	if !reflect.DeepEqual(d.removed, []string{"chaos-abc", "chaos-abc"}) {
		t.Errorf("removed %v", d.removed)
	}
	runs, _ := os.ReadDir(filepath.Join(p.StateDir, "runs"))
	if len(runs) != 0 {
		t.Errorf("state left behind: %v", runs)
	}
}

// Teardown follows every Provision, failed ones included.
func TestTeardownAfterAFailedStart(t *testing.T) {
	kcPath := sandbox(t)
	before, _ := os.ReadFile(kcPath) //nolint:gosec // the test's own file
	d := &fakeDocker{startErr: errors.New("no docker")}
	p := newProvider(t, d, &fakeKube{})
	if _, err := p.Provision(context.Background(), &chaos.ProvisionRequest{RunId: "chaos-x"}, &steps{}); err == nil {
		t.Fatal("want the start error")
	}
	if _, err := os.Stat(p.recordPath("chaos-x")); err != nil {
		t.Fatalf("no record before the start: %v", err)
	}
	if err := p.Teardown(context.Background(), &chaos.TeardownRequest{RunId: "chaos-x"}, &steps{}); err != nil {
		t.Fatal(err)
	}
	if len(d.removed) != 1 {
		t.Errorf("removed %v, want the run's label swept", d.removed)
	}
	after, _ := os.ReadFile(kcPath) //nolint:gosec // the test's own file
	if string(after) != string(before) {
		t.Errorf("the user's kubeconfig changed:\n%s", after)
	}
}

// Teardown with nothing ever provisioned is a no-op, and touches no kubeconfig.
func TestTeardownOfNothing(t *testing.T) {
	kcPath := sandbox(t)
	before, _ := os.ReadFile(kcPath) //nolint:gosec // the test's own file
	p := newProvider(t, &fakeDocker{}, &fakeKube{})
	if err := p.Teardown(context.Background(), &chaos.TeardownRequest{RunId: "chaos-none"}, &steps{}); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(kcPath) //nolint:gosec // the test's own file
	if string(after) != string(before) {
		t.Errorf("the user's kubeconfig changed:\n%s", after)
	}
}

func TestProvisionRefusesBeforeStartingAnything(t *testing.T) {
	cases := map[string]*chaos.ProvisionRequest{
		"a bad run id":       {RunId: "../x"},
		"an unknown option":  {RunId: "chaos-a", Options: map[string]string{"nope": "1"}},
		"a missing manifest": {RunId: "chaos-a", Options: map[string]string{"manifest": "/does/not/exist.yaml"}},
		"environment files that are not there": {
			RunId: "chaos-a", EnvironmentFiles: []string{"/does/not/exist/compose.yaml"},
			Options: map[string]string{"kind-compose": "false"},
		},
		"a declared rig of nothing": {RunId: "chaos-a", Rig: &chaos.RigSpec{Components: []string{"web"}}},
		"no kind-compose": {
			RunId: "chaos-a", Options: map[string]string{"file": "x.yaml", "kind-compose": "/does/not/exist"},
		},
		"a knob for no thing": {RunId: "chaos-a", Options: map[string]string{"http-port.web": "80"}},
		"a bad workload": {
			RunId:   "chaos-a",
			Options: map[string]string{"component.web": "app=web", "workload.web": "Pod/web"},
		},
		"a selector of no key": {RunId: "chaos-a", Options: map[string]string{"component.web": "web"}},
	}
	for name, req := range cases {
		sandbox(t)
		d := &fakeDocker{}
		p := newProvider(t, d, &fakeKube{})
		_, err := p.Provision(context.Background(), req, &steps{})
		if c := status.Code(err); c != codes.InvalidArgument {
			t.Errorf("%s: err %v, want InvalidArgument", name, err)
		}
		if len(d.started) != 0 {
			t.Errorf("%s: started a cluster", name)
		}
	}
}

// chaos-mesh=false installs none; chaos-mesh-version picks another; a failed
// install fails the Provision, and Teardown still removes the run.
func TestChaosMeshOptions(t *testing.T) {
	for name, tc := range map[string]struct {
		opts    map[string]string
		err     error
		want    []string
		wantErr bool
	}{
		"off":     {opts: map[string]string{"chaos-mesh": "false"}},
		"version": {opts: map[string]string{"chaos-mesh-version": "2.7.2"}, want: []string{"k3s-provider-chaos-v 2.7.2 k3s-provider"}},
		"fails": {
			err: errors.New("boom"), wantErr: true,
			want: []string{"k3s-provider-chaos-v " + chaosmesh.DefaultVersion + " k3s-provider"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			sandbox(t)
			d, k := &fakeDocker{}, &fakeKube{chaosMeshErr: tc.err}
			p := newProvider(t, d, k)
			_, err := p.Provision(context.Background(), &chaos.ProvisionRequest{RunId: "chaos-v", Options: tc.opts}, &steps{})
			if (err != nil) != tc.wantErr {
				t.Fatalf("err %v, want error %v", err, tc.wantErr)
			}
			if !reflect.DeepEqual(k.chaosMesh, tc.want) {
				t.Errorf("installs %q, want %q", k.chaosMesh, tc.want)
			}
			if err := p.Teardown(context.Background(), &chaos.TeardownRequest{RunId: "chaos-v"}, &steps{}); err != nil {
				t.Fatal(err)
			}
			if len(d.removed) != 1 {
				t.Errorf("removed %v", d.removed)
			}
		})
	}
	sandbox(t)
	req := &chaos.ProvisionRequest{RunId: "chaos-v", Options: map[string]string{"chaos-mesh": "maybe"}}
	_, err := newProvider(t, &fakeDocker{}, &fakeKube{}).Provision(context.Background(), req, &steps{})
	if status.Code(err) != codes.InvalidArgument {
		t.Errorf("chaos-mesh=maybe: %v, want InvalidArgument", err)
	}
}

// The default installs Prometheus, waits for it to hold samples and names it;
// an endpoint of the caller's, or prometheus=false, installs none.
func TestPrometheusOptions(t *testing.T) {
	for name, tc := range map[string]struct {
		opts      map[string]string
		endpoint  string
		installed bool
	}{
		"default": {endpoint: "monitoring/prometheus:web", installed: true},
		"off":     {opts: map[string]string{"prometheus": "false"}},
		"another": {opts: map[string]string{"prometheus-endpoint": "http://p:9090"}, endpoint: "http://p:9090"},
	} {
		t.Run(name, func(t *testing.T) {
			sandbox(t)
			k := &fakeKube{}
			p := newProvider(t, &fakeDocker{}, k)
			env, err := p.Provision(context.Background(),
				&chaos.ProvisionRequest{RunId: "chaos-p", Options: tc.opts}, &steps{})
			if err != nil {
				t.Fatal(err)
			}
			if got := env.GetEndpoints()[chaos.EndpointPrometheus]; got != tc.endpoint {
				t.Errorf("endpoint %q, want %q", got, tc.endpoint)
			}
			if (len(k.prometheus) > 0) != tc.installed || (len(k.scraped) == 1) != tc.installed {
				t.Errorf("applied %d objects, waited for %v, want installed %v", len(k.prometheus), k.scraped, tc.installed)
			}
		})
	}
}

// fakeKindAWS installs what kind-aws leaves: the instance's state.
type fakeKindAWS struct {
	k     *fakeKube
	err   error
	calls []string
}

func (f *fakeKindAWS) ServicesInstall(
	ctx context.Context, kubeconfig, kubeContext, ns, file string, _ func(string),
) error {
	f.calls = append(f.calls, strings.Join([]string{filepath.Base(kubeconfig), kubeContext, ns, filepath.Base(file)}, " "))
	if f.err != nil {
		return f.err
	}
	if len(f.k.applied) > 0 {
		return errors.New("the manifests went in before the stand-ins they connect to")
	}
	_, err := f.k.cs.CoreV1().ConfigMaps(ns).Create(ctx, &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "kind-aws-services"},
		Data:       map[string]string{"endpoints": "master.r.abc.use1.cache.amazonaws.com elasticache-r"},
	}, metav1.CreateOptions{})
	return err
}

// The services option installs the config's stand-ins into the run's own
// context and namespace, before the manifests, and names them in the
// descriptor beside Prometheus.
func TestServices(t *testing.T) {
	sandbox(t)
	dir := t.TempDir()
	for name, body := range map[string]string{
		"aws.yml": "elasticache: [{primaryEndpoint: master.r.abc.use1.cache.amazonaws.com}]\ns3: {buckets: [b]}\n" +
			"podIdentity: [{namespace: app, serviceAccount: data-sync, roleArn: r}]\n",
		"web.yaml":  manifest,
		"sync.yaml": "apiVersion: v1\nkind: Pod\nmetadata: {name: sync}\nspec:\n  serviceAccountName: data-sync\n  containers: [{name: app, image: x}]\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	k := &fakeKube{cs: fake.NewClientset()}
	ka := &fakeKindAWS{k: k}
	d := &fakeDocker{}
	p := newProvider(t, d, k)
	p.KindAWS = func(string) KindAWS { return ka }
	s := &steps{}
	req := &chaos.ProvisionRequest{
		RunId: "chaos-s", WorkDir: dir, Options: map[string]string{"services": "aws.yml", "manifest": "web.yaml,sync.yaml"},
	}
	env, err := p.Provision(t.Context(), req, s)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"chaos-s.kubeconfig k3s-provider-chaos-s chaos-s aws.yml"}; !reflect.DeepEqual(ka.calls, want) {
		t.Errorf("installs %q, want %q", ka.calls, want)
	}
	want := map[string]string{"prometheus": "monitoring/prometheus:web", "redis": "chaos-s/elasticache-r:6379"}
	if !reflect.DeepEqual(env.GetEndpoints(), want) {
		t.Errorf("endpoints %v, want %v", env.GetEndpoints(), want)
	}
	// The pod running as the entry's ServiceAccount was applied with its keys.
	var sync *unstructured.Unstructured
	for _, u := range k.applied {
		if u.GetName() == "sync" {
			sync = u
		}
	}
	if sync == nil || !strings.Contains(fmt.Sprint(sync.Object), "chaos-s.data-sync.AWS_ACCESS_KEY_ID") {
		t.Errorf("the data-sync pod was applied without its keys: %v", sync)
	}
	// kind-aws installs s3: (0.7.0 and later): nothing says it was left out.
	if strings.Contains(strings.Join(s.lines, "\n"), "not installed") {
		t.Errorf("a run says s3 was left out: %q", s.lines)
	}

	// A failed install fails the Provision; a config that does not parse, or
	// is missing, or a kind-aws that is not there, is refused before a
	// cluster exists.
	ka.err = errors.New("boom")
	req.RunId = "chaos-t"
	if _, err := p.Provision(t.Context(), req, s); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("a failed install: %v", err)
	}
	started := len(d.started)
	req.Options["services"] = "nope.yml"
	if _, err := p.Provision(t.Context(), req, s); status.Code(err) != codes.InvalidArgument {
		t.Errorf("a missing config: %v, want InvalidArgument", err)
	}
	p.KindAWS = nil
	req.Options["services"], req.Options["kind-aws"] = "aws.yml", filepath.Join(dir, "no-kind-aws")
	if _, err := p.Provision(t.Context(), req, s); status.Code(err) != codes.InvalidArgument {
		t.Errorf("a missing kind-aws: %v, want InvalidArgument", err)
	}
	delete(req.Options, "kind-aws")
	req.Options["kind-compose"] = filepath.Join(dir, "no-kind-compose")
	if _, err := p.Provision(t.Context(), req, s); status.Code(err) != codes.InvalidArgument ||
		!strings.Contains(err.Error(), "kind-compose v0.7.0") {
		t.Errorf("the pinned kind-aws with no kind-compose: %v, want InvalidArgument naming kind-compose", err)
	}
	// A kind-aws binary still runs through kind-compose, as a dev override.
	req.Options["kind-aws"] = os.Args[0]
	if _, err := p.Provision(t.Context(), req, s); status.Code(err) != codes.InvalidArgument ||
		!strings.Contains(err.Error(), "kind-compose v0.7.0") {
		t.Errorf("a kind-aws binary with no kind-compose: %v, want InvalidArgument naming kind-compose", err)
	}
	delete(req.Options, "kind-aws")
	if len(d.started) != started {
		t.Error("a refused run started a cluster")
	}
}

func TestInfo(t *testing.T) {
	p := &Provider{Version: "v"}
	i, err := p.Info(context.Background())
	if err != nil || i.GetName() != "k3s" || !i.GetCanProvision() || i.GetCanAttach() {
		t.Fatalf("info %v, %v", i, err)
	}
	if !reflect.DeepEqual(i.GetCapabilityNames(), []string{
		chaos.CapChaosMesh, chaos.CapContainerUsage, chaos.CapRedis, chaos.CapKafkaAdmin,
	}) {
		t.Errorf("capabilities %v", i.GetCapabilityNames())
	}
	if _, err := p.Attach(context.Background(), nil); err == nil || !strings.Contains(err.Error(), "not supported") {
		t.Errorf("attach: %v", err)
	}
}
