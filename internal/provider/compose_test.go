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

	"github.com/blairham/k3s-provider/internal/kc"
)

// fakeKC answers as kind-compose does for the project model describes.
type fakeKC struct {
	model  string
	upErr  error
	config string // the kind-compose.yml Up was given
	file   string // the first compose file's content, at Up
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
