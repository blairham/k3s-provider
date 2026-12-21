// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/blairham/chaos-lab/pkg/chaos"
	sdk "github.com/blairham/chaos-lab/sdk/go/provider"
	"github.com/blairham/chaos-lab/sdk/go/rig"
	"sigs.k8s.io/yaml"

	"github.com/blairham/k3s-provider/internal/k3s"
	"github.com/blairham/k3s-provider/internal/kc"
)

// A compose project in a run: the scenario's environment files, else the
// environment it declares, else the file option, deployed by kind-compose
// into the run's namespace as a context target. Nothing of it needs taking
// down but what is outside the cluster: kind-compose's state, which is kept
// beside the run's record, and the images docker built, which the record
// names. Published ports become a LoadBalancer Service, where kind-compose's
// default would leave a forwarder process running on this machine.

// KindCompose runs kind-compose; the CLI satisfies it, tests fake it.
type KindCompose interface {
	Model(ctx context.Context, p kc.Project) (*kc.Model, error)
	Up(ctx context.Context, p kc.Project, line func(string)) error
	Describe(ctx context.Context, p kc.Project) (*kc.Description, error)
}

// composeProject is the compose project a run deploys.
type composeProject struct {
	kc.Project
	// images are the names docker gives what it builds for the run alone; a
	// service that names its own image: keeps it, as with docker compose.
	images []string
	// model is the project as kind-compose config resolves it.
	model *kc.Model
	// builds is set when the project builds any image, so needs a registry.
	builds bool
}

func (p *Provider) kindCompose(bin string) KindCompose {
	if p.KindCompose != nil {
		return p.KindCompose(bin)
	}
	return kc.CLI{Bin: bin}
}

// compose finds and checks the run's compose project, before anything is
// created; nil when the run has none. The scenario's own environment wins
// over the options that name one, manifests and components included.
func (p *Provider) compose(
	ctx context.Context, req *sdk.ProvisionRequest, o *options, base string,
) (*composeProject, error) {
	runID := req.GetRunId()
	files, own := req.GetEnvironmentFiles(), true
	var declared map[string]rig.Component
	switch {
	case len(files) > 0:
	case len(req.GetRig().GetComponents()) > 0:
		file, comps, err := p.renderRig(runID, req.GetRig(), base)
		if err != nil {
			return nil, err
		}
		files, declared = []string{file}, comps
	case len(o.files) > 0:
		files, own = o.files, false
	default:
		return nil, o.checkComponents(nil)
	}
	if p.KindCompose == nil {
		if _, err := exec.LookPath(o.kindCompose); err != nil {
			return nil, fmt.Errorf("a compose project needs kind-compose: %w", err)
		}
	}
	proj := &composeProject{Project: kc.Project{Name: runID, Files: files, StateDir: p.runPath(runID, composeState)}}
	m, err := p.kindCompose(o.kindCompose).Model(ctx, proj.Project)
	if err != nil {
		return nil, err
	}
	proj.model = m
	if cerr := proj.readImages(m); cerr != nil {
		return nil, cerr
	}
	if own {
		o.manifests = nil
		o.onlyServices(m)
	}
	if cerr := o.checkComponents(m); cerr != nil {
		return nil, cerr
	}
	for name, d := range declared {
		c := o.component(name)
		if c.httpPort == 0 {
			c.httpPort = d.HTTPPort
		}
		if c.readyPath == "" {
			c.readyPath = d.ReadyPath
		}
		c.httpTLS = d.TLS
		if d.KafkaBroker {
			o.kafkaBrokers = append(o.kafkaBrokers, name)
		}
	}
	slices.Sort(o.kafkaBrokers)
	return proj, nil
}

// readImages notes what m builds, and refuses an image named for a real
// registry: kind-compose pushes such an image where its name says, so a run
// would publish a test build there.
func (c *composeProject) readImages(m *kc.Model) error {
	for name, image := range m.Built() {
		c.builds = true
		if image == "" {
			c.images = append(c.images, c.Name+"-"+name)
			continue
		}
		if host, _, ok := strings.Cut(image, "/"); ok && (strings.ContainsAny(host, ".:") || host == "localhost") {
			return fmt.Errorf("service %s builds %s, which kind-compose would push to %s; "+
				"take the registry out of its image name", name, image, host)
		}
	}
	sort.Strings(c.images)
	return nil
}

// onlyServices keeps what the options say about m's services and nothing
// else: selectors and workloads come from what kind-compose deploys.
func (o *options) onlyServices(m *kc.Model) {
	for name, c := range o.components {
		if _, ok := m.Services[name]; !ok {
			delete(o.components, name)
			continue
		}
		o.components[name] = &component{httpPort: c.httpPort, readyPath: c.readyPath}
	}
}

// checkComponents refuses options for a component that nothing has, and a
// component that both component.<name> and the compose project m (nil for
// none) define.
func (o *options) checkComponents(m *kc.Model) error {
	names := make([]string, 0, len(o.components))
	for name := range o.components {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		service := false
		if m != nil {
			_, service = m.Services[name]
		}
		switch declared := o.components[name].selector != nil; {
		case declared && service:
			return fmt.Errorf("provider option %s%s: the compose project has a service of that name", prefSelector, name)
		case !declared && !service:
			return fmt.Errorf("provider options for %s: no %s%s=<selector> and no compose service names that component",
				name, prefSelector, name)
		}
	}
	return nil
}

// component is the named component, added when the options said nothing of it.
func (o *options) component(name string) *component {
	c := o.components[name]
	if c == nil {
		c = &component{}
		o.components[name] = c
	}
	return c
}

// renderRig renders the environment a scenario declares into the run's
// compose file, beside its record. Relative paths in it resolve against base.
func (p *Provider) renderRig(runID string, spec *chaos.RigSpec, base string) (string, map[string]rig.Component, error) {
	proj, err := rig.Compose(spec, rig.Options{BaseDir: base})
	if err != nil {
		return "", nil, err
	}
	path := p.runPath(runID, composeFile)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", nil, err
	}
	// 0600: environment overrides can carry secrets.
	if err := os.WriteFile(path, proj.YAML, 0o600); err != nil {
		return "", nil, err
	}
	return path, proj.Components, nil
}

// registryRef is where the run's built images are pushed, "" without a
// registry. The run id in it makes every such reference the run's own, on
// whatever port.
func registryRef(runID string, port int) string {
	if port == 0 {
		return ""
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) + "/" + runID
}

// deployCompose points kind-compose at the run's cluster, brings the project
// up in the run's namespace, and gives o's components the pods it made.
func (p *Provider) deployCompose(
	ctx context.Context, runID string, proj *composeProject, registry string, o options, pr sdk.Progress,
) error {
	name := k3s.Name(runID)
	target := map[string]any{
		"context": name, "kubeconfig": p.kubeconfigPath(runID), "namespace": runID,
		"publish": map[string]any{"type": "loadBalancer"},
	}
	if registry != "" {
		target["registry"] = registry
	}
	b, err := yaml.Marshal(map[string]any{"targets": map[string]any{"chaos-lab": target}})
	if err != nil {
		return err
	}
	proj.Config = p.runPath(runID, composeConfig)
	if uerr := os.WriteFile(proj.Config, b, 0o600); uerr != nil {
		return uerr
	}
	if o.services != "" {
		if kerr := p.composeKeys(runID, proj, o.services, pr); kerr != nil {
			return kerr
		}
	}
	run := p.kindCompose(o.kindCompose)
	pr.Step("kind-compose up " + runID)
	start := time.Now()
	if uerr := run.Up(ctx, proj.Project, func(l string) { pr.Log("kind-compose", l) }); uerr != nil {
		return uerr
	}
	d, err := run.Describe(ctx, proj.Project)
	if err != nil {
		return err
	}
	if d.Context != name || d.Namespace != runID {
		return fmt.Errorf("kind-compose deployed to %s/%s, not the run's %s/%s", d.Context, d.Namespace, name, runID)
	}
	for _, s := range d.Services {
		c := o.component(s.Name)
		c.selector, c.container = s.MatchLabels, s.Container
		if s.Controller != nil {
			c.workloadKind, c.workloadName = s.Controller.Kind, s.Controller.Name
		}
	}
	pr.Step(fmt.Sprintf("%d service(s) up in %s", len(d.Services), time.Since(start).Round(time.Second)))
	return nil
}
