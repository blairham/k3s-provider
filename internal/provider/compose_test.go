// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/blairham/chaos-lab/pkg/chaos"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/yaml"

	"github.com/blairham/k3s-provider/internal/kc"
)

// fakeKC answers as kind-compose does for the project model describes.
type fakeKC struct {
	model  string
	upErr  error
	config string // the kind-compose.yml Up was given
	file   string // the first compose file's content, at Up
	last   string // the last compose file's content, at Up
	up     []kc.Project
}

func (f *fakeKC) Model(context.Context, kc.Project) (*kc.Model, error) {
	var m kc.Model
	return &m, json.Unmarshal([]byte(f.model), &m)
}

func (f *fakeKC) Up(_ context.Context, p kc.Project, _ func(string)) error {
	f.up = append(f.up, p)
	cfg, err := os.ReadFile(p.Config)
	f.config = string(cfg)
	if b, rerr := os.ReadFile(p.Files[len(p.Files)-1]); rerr == nil {
		f.last = string(b)
	}
	if b, rerr := os.ReadFile(p.Files[0]); rerr == nil {
		f.file = string(b)
	}
	return errors.Join(err, f.upErr)
}

func (f *fakeKC) Describe(_ context.Context, p kc.Project) (*kc.Description, error) {
	var d kc.Description
	err := json.Unmarshal([]byte(`{"context":"k3s-provider-`+p.Name+`","namespace":"`+p.Name+`","services":[
		{"name":"web","container":"web","matchLabels":{"svc":"web"},"controller":{"kind":"StatefulSet","name":"web"}},
		{"name":"job","container":"job","matchLabels":{"svc":"job"}}]}`), &d)
	return &d, err
}

func composeProvider(t *testing.T, model string) (*Provider, *fakeDocker, *fakeKube, *fakeKC) {
	t.Helper()
	sandbox(t)
	d, k, f := &fakeDocker{}, &fakeKube{}, &fakeKC{model: model}
	p := newProvider(t, d, k)
	p.KindCompose = func(string) KindCompose { return f }
	return p, d, k, f
}

const (
	pulled = `{"services":{"web":{"image":"nginx"},"job":{"image":"busybox"}}}`
	built  = `{"services":{"web":{"build":{"context":"/x"}},"job":{"build":{"context":"/x"},"image":"mine:dev"}}}`
)

// A project that builds gets a registry, is pointed at the run's cluster and
// namespace, and describes its pods; Teardown removes what docker kept.
func TestProvisionDeploysAComposeProject(t *testing.T) {
	p, d, _, f := composeProvider(t, built)
	env, err := p.Provision(t.Context(), &chaos.ProvisionRequest{
		RunId: "chaos-c", WorkDir: "/w",
		Options: map[string]string{"file": "compose.yaml", "http-port.web": "8080", "ready-path.web": "/ready"},
	}, &steps{})
	if err != nil {
		t.Fatal(err)
	}
	web, job := env.GetComponents()["web"], env.GetComponents()["job"]
	if web.GetSelector()["svc"] != "web" || web.GetWorkloadKind() != "StatefulSet" || web.GetWorkloadName() != "web" ||
		web.GetHttpPort() != 8080 || web.GetReadyPath() != "/ready" || web.GetContainer() != "web" {
		t.Errorf("web = %v", web)
	}
	if job.GetSelector()["svc"] != "job" || job.GetWorkloadKind() != "" {
		t.Errorf("job = %v", job)
	}
	if len(f.up) != 1 || f.up[0].Name != "chaos-c" || !reflect.DeepEqual(f.up[0].Files, []string{"/w/compose.yaml"}) {
		t.Errorf("up %+v", f.up)
	}
	for _, want := range []string{
		"context: k3s-provider-chaos-c", "namespace: chaos-c", "registry: 127.0.0.1:41235/chaos-c",
		"type: loadBalancer", "kubeconfig: " + p.kubeconfigPath("chaos-c"),
	} {
		if !strings.Contains(f.config, want) {
			t.Errorf("the target lacks %q:\n%s", want, f.config)
		}
	}
	if err := p.Teardown(t.Context(), &chaos.TeardownRequest{RunId: "chaos-c"}, &steps{}); err != nil {
		t.Fatal(err)
	}
	// mine:dev is the user's own name, left as docker compose leaves it.
	if want := []string{"chaos-c-web 127.0.0.1:41235/chaos-c"}; !reflect.DeepEqual(d.images, want) {
		t.Errorf("images removed %q, want %q", d.images, want)
	}
	if left, _ := os.ReadDir(filepath.Join(p.StateDir, "runs")); len(left) != 0 {
		t.Errorf("state left: %v", left)
	}
}

// A scenario's declared environment is rendered and wins over the options'
// manifests and components; its port and ready path reach the descriptor.
func TestProvisionDeploysADeclaredEnvironment(t *testing.T) {
	p, d, k, f := composeProvider(t, pulled)
	env, err := p.Provision(t.Context(), &chaos.ProvisionRequest{
		RunId: "chaos-r",
		Rig: &chaos.RigSpec{Components: []string{"web"}, Knobs: map[string]string{
			"web.image": "nginx", "web.http_port": "80", "web.ready_path": "/up",
		}},
		Options: map[string]string{
			"manifest": "/does/not/exist.yaml", "component.web": "app=other", "workload.web": "Deployment/other",
			"component.gone": "app=gone", "http-port.gone": "1",
		},
	}, &steps{})
	if err != nil {
		t.Fatal(err)
	}
	web := env.GetComponents()["web"]
	if !reflect.DeepEqual(web.GetSelector(), map[string]string{"svc": "web"}) || web.GetWorkloadName() != "web" ||
		web.GetHttpPort() != 80 || web.GetReadyPath() != "/up" {
		t.Errorf("web = %v", web)
	}
	if env.GetComponents()["gone"] != nil || len(k.applied) != 0 {
		t.Errorf("the options' components or manifests are in the scenario's environment: %v", env.GetComponents())
	}
	if !strings.Contains(f.file, "image: nginx") {
		t.Errorf("rendered file:\n%s", f.file)
	}
	if strings.Contains(f.config, "registry") {
		t.Errorf("a registry for a project that builds nothing:\n%s", f.config)
	}
	if err := p.Teardown(t.Context(), &chaos.TeardownRequest{RunId: "chaos-r"}, &steps{}); err != nil {
		t.Fatal(err)
	}
	if len(d.images) != 0 {
		t.Errorf("removed images %q of a project that built none", d.images)
	}
	if left, _ := os.ReadDir(filepath.Join(p.StateDir, "runs")); len(left) != 0 {
		t.Errorf("state left: %v", left)
	}
}

// Refused before a cluster exists, and with nothing left in the state dir.
func TestComposeRefusals(t *testing.T) {
	for name, tc := range map[string]struct {
		model string
		opts  map[string]string
		want  string
	}{
		"a build named for a real registry": {
			model: `{"services":{"web":{"build":{},"image":"ghcr.io/me/web:1"}}}`, want: "would push to ghcr.io",
		},
		"a port for no service":     {model: pulled, opts: map[string]string{"http-port.nope": "80"}, want: "nope"},
		"a component and a service": {model: pulled, opts: map[string]string{"component.web": "app=web"}, want: "component.web"},
	} {
		t.Run(name, func(t *testing.T) {
			p, d, _, _ := composeProvider(t, tc.model)
			opts := map[string]string{"file": "/w/compose.yaml"}
			for k, v := range tc.opts {
				opts[k] = v
			}
			_, err := p.Provision(t.Context(), &chaos.ProvisionRequest{RunId: "chaos-n", Options: opts}, &steps{})
			if status.Code(err) != codes.InvalidArgument || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err %v, want InvalidArgument naming %q", err, tc.want)
			}
			if len(d.started) != 0 {
				t.Error("started a cluster")
			}
		})
	}
	p, _, _, _ := composeProvider(t, `{"services":{"web":{"build":{},"image":"localhost/web"}}}`)
	rig := &chaos.RigSpec{Components: []string{"web"}, Knobs: map[string]string{"web.image": "nginx"}}
	if _, err := p.Provision(t.Context(), &chaos.ProvisionRequest{RunId: "chaos-n", Rig: rig}, &steps{}); err == nil {
		t.Error("localhost/web: want a refusal")
	}
	if left, _ := os.ReadDir(filepath.Join(p.StateDir, "runs")); len(left) != 0 {
		t.Errorf("a refusal left %v", left)
	}
}

// What docker built is removed after a failed up as well.
func TestTeardownAfterAFailedUp(t *testing.T) {
	p, d, _, f := composeProvider(t, built)
	f.upErr = errors.New("boom")
	req := &chaos.ProvisionRequest{RunId: "chaos-f", Options: map[string]string{"file": "/w/compose.yaml"}}
	if _, err := p.Provision(t.Context(), req, &steps{}); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err %v", err)
	}
	if err := p.Teardown(t.Context(), &chaos.TeardownRequest{RunId: "chaos-f"}, &steps{}); err != nil {
		t.Fatal(err)
	}
	if len(d.images) != 1 {
		t.Errorf("images removed %q", d.images)
	}
}

// Teardown removes the services' kind-compose project with the run's other
// files: its state names the run's cluster, which is gone.
func TestTeardownRemovesTheServicesProject(t *testing.T) {
	p, _, _, _ := composeProvider(t, built)
	dir := p.runPath("chaos-s", kindAWSProject)
	if err := os.MkdirAll(filepath.Join(dir, "state"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := p.Teardown(t.Context(), &chaos.TeardownRequest{RunId: "chaos-s"}, &steps{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s survived Teardown (%v)", dir, err)
	}
}

// A compose service running as a podIdentity entry's ServiceAccount gets its
// static keys by secretEnv, and the run's endpoints, in an override layered
// last; the service's own environment and secretEnv win, and a service with
// no entry's ServiceAccount gets nothing.
func TestComposeServicesGetTheStaticKeys(t *testing.T) {
	p, _, k, f := composeProvider(t, `{"services":{
		"web":{"image":"nginx","environment":{"AWS_REGION":"us-west-2"},
			"x-kind-compose":{"serviceAccount":"data-sync","secretEnv":{"DB_PASS":{"secret":"db","key":"p"},
				"AWS_SECRET_ACCESS_KEY":{"secret":"mine","key":"s"}}}},
		"job":{"image":"busybox","x-kind-compose":{"serviceAccount":"other"}}}}`)
	k.cs = fake.NewClientset()
	p.KindAWS = func(string) KindAWS { return &fakeKindAWS{k: k} }
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aws.yml"), []byte(
		"s3: {buckets: [b]}\npodIdentity: [{namespace: app, serviceAccount: data-sync, roleArn: r}]\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &steps{}
	if _, err := p.Provision(t.Context(), &chaos.ProvisionRequest{
		RunId: "chaos-k", WorkDir: dir, Options: map[string]string{"file": "compose.yaml", "services": "aws.yml"},
	}, s); err != nil {
		t.Fatal(err)
	}
	if len(f.up) != 1 || len(f.up[0].Files) != 2 || f.up[0].Files[1] != p.runPath("chaos-k", composeKeysFile) {
		t.Fatalf("up %+v; want the keys override last", f.up)
	}
	var o struct {
		Services map[string]struct {
			Environment map[string]string `json:"environment"`
			Ext         struct {
				SecretEnv      map[string]map[string]string `json:"secretEnv"`
				ServiceAccount string                       `json:"serviceAccount"`
			} `json:"x-kind-compose"`
		} `json:"services"`
	}
	if err := yaml.Unmarshal([]byte(f.last), &o); err != nil {
		t.Fatal(err)
	}
	if _, ok := o.Services["job"]; ok || len(o.Services) != 1 {
		t.Errorf("services changed: %v; want web only", o.Services)
	}
	web := o.Services["web"]
	want := map[string]map[string]string{
		"DB_PASS":               {"secret": "db", "key": "p"},
		"AWS_ACCESS_KEY_ID":     {"secret": "kind-aws-iam", "key": "chaos-k.data-sync.AWS_ACCESS_KEY_ID"},
		"AWS_SECRET_ACCESS_KEY": {"secret": "mine", "key": "s"},
	}
	if web.Ext.ServiceAccount != "data-sync" || !reflect.DeepEqual(web.Ext.SecretEnv, want) {
		t.Errorf("web's x-kind-compose = %+v", web.Ext)
	}
	if wantEnv := map[string]string{
		"AWS_ENDPOINT_URL_STS": "http://sts.chaos-k.svc.cluster.local",
		"AWS_ENDPOINT_URL_S3":  "http://s3.chaos-k.svc.cluster.local:8333",
	}; !reflect.DeepEqual(web.Environment, wantEnv) {
		t.Errorf("web's environment = %v, want %v (its own AWS_REGION kept)", web.Environment, wantEnv)
	}
	if !strings.Contains(strings.Join(s.lines, "\n"), "static keys from kind-aws-iam for service(s) web") {
		t.Errorf("nothing says web got keys: %q", s.lines)
	}
	if err := p.Teardown(t.Context(), &chaos.TeardownRequest{RunId: "chaos-k"}, &steps{}); err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(filepath.Join(p.StateDir, "runs")); len(left) != 0 {
		t.Errorf("state left: %v", left)
	}
}

// With no s3: and no RDS IAM, kind-aws makes no keys, and the project gets no
// override.
func TestComposeNoKeysWithoutS3(t *testing.T) {
	p, _, k, f := composeProvider(
		t,
		`{"services":{"web":{"image":"nginx","x-kind-compose":{"serviceAccount":"data-sync"}}}}`,
	)
	k.cs = fake.NewClientset()
	p.KindAWS = func(string) KindAWS { return &fakeKindAWS{k: k} }
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "aws.yml"), []byte(
		"elasticache: [{primaryEndpoint: master.r.abc.use1.cache.amazonaws.com}]\npodIdentity: [{serviceAccount: data-sync}]\n",
	),
		0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Provision(t.Context(), &chaos.ProvisionRequest{
		RunId: "chaos-n", WorkDir: dir, Options: map[string]string{"file": "compose.yaml", "services": "aws.yml"},
	}, &steps{}); err != nil {
		t.Fatal(err)
	}
	if len(f.up) != 1 || len(f.up[0].Files) != 1 {
		t.Errorf("up %+v; want no override", f.up)
	}
}
