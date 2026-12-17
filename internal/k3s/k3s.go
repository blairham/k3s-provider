// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package k3s runs one k3s server in one docker container and removes it
// again.
//
// Each run gets a docker network of its own with a fixed subnet, and the
// container a fixed IP on it and a fixed host port for the API server. On the
// default bridge a restarted container can come back with another IP, and the
// k3s server then exits right after logging "NodeIPs changed".
//
// The container dies with the process that started it. Its entrypoint is a
// shell wrapper that stops k3s when its stdin reaches end of file; Start
// attaches to that stdin before the container starts and holds the
// connection, and the container is created with StdinOnce, so the daemon
// closes the container's stdin when that connection goes away. The operating
// system closes it when the provider exits, SIGKILL included, and AutoRemove
// then removes the stopped container. Everything carries the run's label, so
// Remove finds it from the run id alone, and the owning process's pid and host
// name, so a later sweep can tell whose run is gone.
package k3s

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
	"k8s.io/client-go/tools/clientcmd"
)

// Image is the pinned k3s server image. Renovate moves it.
const Image = "rancher/k3s:v1.37.4-k3s1@sha256:df13d70f3ae9f8b4fc60516ef6c78d6f7da7367e41016611ed9a7f2e9b804f9a"

// Labels on everything a run creates.
const (
	// LabelRun holds the run id.
	LabelRun = "io.github.blairham.k3s-provider.run"
	// LabelManaged marks the provider's own objects, for List.
	LabelManaged = "io.github.blairham.k3s-provider"
	// LabelPID holds the pid of the provider that created the object.
	LabelPID = "io.github.blairham.k3s-provider.pid"
	// LabelHost holds the host name of the machine that provider ran on: a
	// pid means nothing on another machine.
	LabelHost = "io.github.blairham.k3s-provider.host"
)

// KeepLine is the line that, written to the wrapper's stdin, tells it to
// stop watching stdin, so the cluster outlives the connection (chaos-lab
// -keep).
const KeepLine = "keep"

// wrapper is the container's entrypoint for the server binary bin, run as
// `sh -c <wrapper> k3s-provider <k3s args>`. k3s keeps the shell's pid (1, as
// in the image); a background subshell holds the container's stdin and, when
// it reaches end of file, sends k3s ($$, the pid it was exec'd into)
// SIGTERM, on which k3s exits and the container stops. A KeepLine line ends
// the watch instead. k3s itself reads /dev/null, so it never holds the
// stdin. A background list's stdin would be /dev/null, so the subshell gets
// the real stdin through fd 3.
func wrapper(bin string) string {
	return `exec 3<&0
( while IFS= read -r line; do [ "$line" = ` + KeepLine + ` ] && exit 0; done; kill -TERM $$ ) <&3 &
exec ` + bin + ` "$@" </dev/null 3<&-`
}

const (
	apiPort        = "6443/tcp"
	registryPort   = 5000 // the run's registry, on the node's network
	kubeconfigPath = "/etc/rancher/k3s/k3s.yaml"
	startTimeout   = 5 * time.Minute
	poll           = 500 * time.Millisecond
	removeTimeout  = time.Minute
	// The fixed subnets are /24s of 10.213.0.0/16, starting at one the run id
	// picks, so concurrent runs rarely try the same one first.
	subnetTries = 256
)

// Name is what a run's container and network are called.
func Name(runID string) string { return "k3s-provider-" + runID }

// Cluster is a started k3s server.
type Cluster struct {
	// Stdin is the attached stdin of the container's wrapper: closing it
	// stops k3s. Nil in tests.
	Stdin      io.WriteCloser
	IP         netip.Addr
	Name       string
	Kubeconfig []byte
	HostPort   int
	// RegistryPort is the host port of the run's registry, 0 without one.
	RegistryPort int
}

// Spec is the cluster to start.
type Spec struct {
	RunID string
	// Image is the k3s server image; "" is the pinned one.
	Image string
	// Registry publishes a port for a registry in the cluster, and has k3s
	// pull from it what was pushed to that port.
	Registry bool
}

// Server is the API server's address from the host.
func (c *Cluster) Server() string { return "https://127.0.0.1:" + strconv.Itoa(c.HostPort) }

// Release closes the attached stdin, which stops k3s. It is safe to call
// more than once, and on a nil Cluster.
func (c *Cluster) Release() {
	if c == nil || c.Stdin == nil {
		return
	}
	_ = c.Stdin.Close() //nolint:errcheck // closing is the signal; a second close fails harmlessly
}

// Keep tells the wrapper to stop watching stdin and then closes it, so the
// cluster outlives this process.
func (c *Cluster) Keep() error {
	if c == nil || c.Stdin == nil {
		return nil
	}
	_, err := io.WriteString(c.Stdin, KeepLine+"\n")
	c.Release()
	return err
}

// hijacked adapts an attach connection to io.WriteCloser.
type hijacked struct{ r client.HijackedResponse }

func (h *hijacked) Write(p []byte) (int, error) { return h.r.Conn.Write(p) }

func (h *hijacked) Close() error {
	h.r.Close()
	return nil
}

// Labels are the labels on everything run runID creates from this process.
func Labels(runID string) map[string]string {
	host, _ := os.Hostname() //nolint:errcheck // "" only means a sweep elsewhere leaves it alone
	return map[string]string{
		LabelRun:     runID,
		LabelManaged: "true",
		LabelPID:     strconv.Itoa(os.Getpid()),
		LabelHost:    host,
	}
}

// Start creates the run's network and starts k3s on it, attached so that it
// stops when this process exits, and returns once k3s has written its
// kubeconfig. Waiting for the API and a Ready node is the caller's. On an
// error, what it created is left for Remove: Teardown always follows a
// Provision.
func Start(ctx context.Context, s Spec, logf func(string)) (*Cluster, error) {
	runID, image := s.RunID, s.Image
	if image == "" {
		image = Image
	}
	cli, err := newClient()
	if err != nil {
		return nil, err
	}
	defer func() { _ = cli.Close() }() //nolint:errcheck // a docker client's Close fails only on an idle connection

	if ierr := ensureImage(ctx, cli, image, logf); ierr != nil {
		return nil, ierr
	}
	name := Name(runID)
	labels := Labels(runID)
	subnet, err := createNetwork(ctx, cli, name, runID, labels)
	if err != nil {
		return nil, err
	}
	ip := subnet.Addr().Next().Next() // .1 is the gateway
	port, err := freePort(ctx)
	if err != nil {
		return nil, err
	}
	regPort := 0
	if s.Registry {
		if regPort, err = freePort(ctx); err != nil {
			return nil, err
		}
	}
	logf(fmt.Sprintf("starting %s on network %s (%s), API on 127.0.0.1:%d", image, name, ip, port))

	created, err := cli.ContainerCreate(ctx, createOptions(name, image, ip, port, regPort, labels))
	if err != nil {
		return nil, fmt.Errorf("create k3s container: %w", err)
	}
	if regPort != 0 {
		// k3s reads it once, when it starts.
		if rerr := copyRegistries(ctx, cli, created.ID, regPort); rerr != nil {
			return nil, rerr
		}
	}
	// Attach before start, so there is no moment when k3s runs with nobody
	// holding its stdin.
	att, err := cli.ContainerAttach(ctx, created.ID, client.ContainerAttachOptions{Stream: true, Stdin: true})
	if err != nil {
		return nil, fmt.Errorf("attach to k3s's stdin: %w", err)
	}
	c := &Cluster{Stdin: &hijacked{r: att.HijackedResponse}, Name: name, IP: ip, HostPort: port, RegistryPort: regPort}
	if _, err = cli.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
		c.Release()
		return nil, fmt.Errorf("start k3s: %w", err)
	}
	if c.Kubeconfig, err = waitKubeconfig(ctx, cli, created.ID); err != nil {
		c.Release()
		return nil, err
	}
	return c, nil
}

// registries is k3s's registries.yaml: images pushed to hostPort on the
// docker host are pulled from the registry on the node itself.
func registries(hostPort int) string {
	return fmt.Sprintf("mirrors:\n  \"127.0.0.1:%d\":\n    endpoint: [\"http://127.0.0.1:%d\"]\n", hostPort, registryPort)
}

// copyRegistries puts registries.yaml into the container id, not yet started.
func copyRegistries(ctx context.Context, cli *client.Client, id string, hostPort int) error {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	body := registries(hostPort)
	for _, h := range []*tar.Header{
		{Name: "rancher/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "rancher/k3s/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "rancher/k3s/registries.yaml", Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(body))},
	} {
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
	}
	if _, err := io.WriteString(tw, body); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	if _, err := cli.CopyToContainer(ctx, id, client.CopyToContainerOptions{
		DestinationPath: "/etc", Content: &b,
	}); err != nil {
		return fmt.Errorf("copy registries.yaml into the k3s container: %w", err)
	}
	return nil
}

// createOptions is the run's k3s container; regPort is 0 without a registry.
func createOptions(
	name, image string,
	ip netip.Addr,
	port, regPort int,
	labels map[string]string,
) client.ContainerCreateOptions {
	loopback := netip.MustParseAddr("127.0.0.1")
	p := network.MustParsePort(apiPort)
	ports := network.PortMap{p: {{HostIP: loopback, HostPort: strconv.Itoa(port)}}}
	exposed := network.PortSet{p: struct{}{}}
	if regPort != 0 {
		r := network.MustParsePort(strconv.Itoa(registryPort) + "/tcp")
		ports[r] = []network.PortBinding{{HostIP: loopback, HostPort: strconv.Itoa(regPort)}}
		exposed[r] = struct{}{}
	}
	return client.ContainerCreateOptions{
		Name: name,
		Config: &container.Config{
			Image:      image,
			Entrypoint: []string{"/bin/sh", "-c", wrapper("/bin/k3s"), "k3s-provider"},
			Cmd: []string{
				"server",
				"--disable=traefik",
				"--disable=metrics-server",
				"--tls-san=127.0.0.1",
				"--tls-san=localhost",
			},
			Env:          []string{"K3S_KUBECONFIG_MODE=600"},
			Labels:       labels,
			ExposedPorts: exposed,
			AttachStdin:  true,
			OpenStdin:    true,
			StdinOnce:    true,
		},
		HostConfig: &container.HostConfig{
			Privileged:   true,
			AutoRemove:   true,
			Tmpfs:        map[string]string{"/run": "", "/var/run": ""},
			PortBindings: ports,
		},
		NetworkingConfig: &network.NetworkingConfig{EndpointsConfig: map[string]*network.EndpointSettings{
			name: {IPAMConfig: &network.EndpointIPAMConfig{IPv4Address: ip}},
		}},
	}
}

// ensureImage pulls image unless the daemon has it.
func ensureImage(ctx context.Context, cli *client.Client, image string, logf func(string)) error {
	if _, err := cli.ImageInspect(ctx, image); err == nil {
		return nil
	} else if !cerrdefs.IsNotFound(err) {
		return fmt.Errorf("inspect image %s: %w", image, err)
	}
	logf("pulling " + image)
	resp, err := cli.ImagePull(ctx, image, client.ImagePullOptions{})
	if err != nil {
		return fmt.Errorf("pull %s: %w", image, err)
	}
	if err := resp.Wait(ctx); err != nil {
		return fmt.Errorf("pull %s: %w", image, err)
	}
	return nil
}

// waitKubeconfig waits until k3s has written a kubeconfig that parses, and
// returns it. A container that stops first is an error.
func waitKubeconfig(ctx context.Context, cli *client.Client, id string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	t := time.NewTicker(poll)
	defer t.Stop()
	var last error
	for {
		ins, err := cli.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
		if err != nil {
			return nil, fmt.Errorf("k3s container: %w", err)
		}
		if st := ins.Container.State; st == nil || !st.Running {
			return nil, errors.New("k3s exited before it wrote its kubeconfig")
		}
		kc, err := readFile(ctx, cli, id, kubeconfigPath)
		if err == nil {
			if _, perr := clientcmd.Load(kc); perr == nil && len(kc) > 0 {
				return kc, nil
			} else if perr != nil {
				err = perr
			}
		}
		last = err
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("k3s wrote no kubeconfig in %s: %w", startTimeout, errors.Join(ctx.Err(), last))
		case <-t.C:
		}
	}
}

// readFile reads one regular file out of a container.
func readFile(ctx context.Context, cli *client.Client, id, path string) ([]byte, error) {
	res, err := cli.CopyFromContainer(ctx, id, client.CopyFromContainerOptions{SourcePath: path})
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Content.Close() }() //nolint:errcheck // read in full; the read error is the one to report
	tr := tar.NewReader(res.Content)
	if _, err := tr.Next(); err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return io.ReadAll(tr)
}

// createNetwork creates the run's bridge network on the first free /24 and
// returns its subnet.
func createNetwork(
	ctx context.Context, cli *client.Client, name, runID string, labels map[string]string,
) (netip.Prefix, error) {
	h := fnv.New32a()
	_, _ = h.Write([]byte(runID))
	start := int(h.Sum32() % subnetTries)
	var last error
	for i := range subnetTries {
		n := (start + i) % subnetTries
		subnet := netip.MustParsePrefix(fmt.Sprintf("10.213.%d.0/24", n))
		_, err := cli.NetworkCreate(ctx, name, client.NetworkCreateOptions{
			Driver: "bridge",
			Labels: labels,
			IPAM: &network.IPAM{Config: []network.IPAMConfig{{
				Subnet:  subnet,
				Gateway: subnet.Addr().Next(),
			}}},
		})
		if err == nil {
			return subnet, nil
		}
		if !strings.Contains(strings.ToLower(err.Error()), "overlap") {
			return netip.Prefix{}, fmt.Errorf("create network %s: %w", name, err)
		}
		last = err
	}
	return netip.Prefix{}, fmt.Errorf("create network %s: no free /24 in 10.213.0.0/16: %w", name, last)
}

// freePort asks the kernel for a free port on 127.0.0.1.
func freePort(ctx context.Context) (int, error) {
	var lc net.ListenConfig
	l, err := lc.Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		return 0, fmt.Errorf("find a free port: %w", err)
	}
	defer func() { _ = l.Close() }() //nolint:errcheck // only the port was wanted
	addr, ok := l.Addr().(*net.TCPAddr)
	if !ok {
		return 0, fmt.Errorf("find a free port: %v is not a TCP address", l.Addr())
	}
	return addr.Port, nil
}

// Remove deletes every container (with its anonymous volumes) and network
// carrying runID's label, and returns their names. Nothing found is not an
// error, so it is idempotent. A container already being removed (AutoRemove
// after k3s stopped) is waited for, so its network can go too.
func Remove(ctx context.Context, runID string) ([]string, error) {
	cli, err := newClient()
	if err != nil {
		return nil, err
	}
	defer func() { _ = cli.Close() }() //nolint:errcheck // a docker client's Close fails only on an idle connection
	ctx, cancel := context.WithTimeout(ctx, removeTimeout)
	defer cancel()
	f := client.Filters{}.Add("label", LabelRun+"="+runID)

	var removed []string
	var errs []error
	ctrs, err := cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: f})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	for _, c := range ctrs.Items {
		_, rerr := cli.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
		if rerr != nil && !cerrdefs.IsNotFound(rerr) && !cerrdefs.IsConflict(rerr) {
			errs = append(errs, fmt.Errorf("remove container %s: %w", containerName(c), rerr))
			continue
		}
		removed = append(removed, "container "+containerName(c))
	}
	if werr := waitGone(ctx, cli, f); werr != nil {
		errs = append(errs, werr)
	}
	nets, err := cli.NetworkList(ctx, client.NetworkListOptions{Filters: f})
	if err != nil {
		return removed, errors.Join(append(errs, fmt.Errorf("list networks: %w", err))...)
	}
	for _, n := range nets.Items {
		if _, rerr := cli.NetworkRemove(ctx, n.ID, client.NetworkRemoveOptions{}); rerr != nil && !cerrdefs.IsNotFound(rerr) {
			errs = append(errs, fmt.Errorf("remove network %s: %w", n.Name, rerr))
			continue
		}
		removed = append(removed, "network "+n.Name)
	}
	return removed, errors.Join(errs...)
}

// RemoveImages untags the named images, and every image under prefix (""
// matches none), and returns what it removed. A missing one is not an error.
// Only a name is taken, so an image the user tagged too keeps that tag.
func RemoveImages(ctx context.Context, names []string, prefix string) ([]string, error) {
	if len(names) == 0 && prefix == "" {
		return nil, nil
	}
	cli, err := newClient()
	if err != nil {
		return nil, err
	}
	defer func() { _ = cli.Close() }() //nolint:errcheck // a docker client's Close fails only on an idle connection
	list, err := cli.ImageList(ctx, client.ImageListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list images: %w", err)
	}
	var tags []string
	for i := range list.Items {
		tags = append(tags, list.Items[i].RepoTags...)
	}
	var removed []string
	var errs []error
	for _, tag := range runTags(tags, names, prefix) {
		if _, rerr := cli.ImageRemove(ctx, tag, client.ImageRemoveOptions{PruneChildren: true}); rerr != nil &&
			!cerrdefs.IsNotFound(rerr) {
			errs = append(errs, fmt.Errorf("remove image %s: %w", tag, rerr))
			continue
		}
		removed = append(removed, tag)
	}
	return removed, errors.Join(errs...)
}

// runTags picks the tags that are one of names, at any tag, or under prefix.
func runTags(tags, names []string, prefix string) []string {
	var out []string
	for _, t := range tags {
		repo := t
		if i := strings.LastIndex(t, ":"); i > strings.LastIndex(t, "/") {
			repo = t[:i]
		}
		if slices.Contains(names, repo) || (prefix != "" && strings.HasPrefix(t, prefix+"/")) {
			out = append(out, t)
		}
	}
	return out
}

// waitGone waits until no container matches f.
func waitGone(ctx context.Context, cli *client.Client, f client.Filters) error {
	for {
		ctrs, err := cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: f})
		if err != nil {
			return fmt.Errorf("list containers: %w", err)
		}
		if len(ctrs.Items) == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("container %s still there: %w", containerName(ctrs.Items[0]), ctx.Err())
		case <-time.After(poll):
		}
	}
}

// Object is a container or network of the provider's, with the labels a
// sweep reads.
type Object struct {
	Kind, Name, RunID, Host, State string
	PID                            int
	// Running is true for a running container.
	Running bool
}

// Objects lists every container and network the provider created on the
// docker host.
func Objects(ctx context.Context) ([]Object, error) {
	cli, err := newClient()
	if err != nil {
		return nil, err
	}
	defer func() { _ = cli.Close() }() //nolint:errcheck // a docker client's Close fails only on an idle connection
	f := client.Filters{}.Add("label", LabelManaged+"=true")
	ctrs, err := cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: f})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	var objs []Object
	for _, c := range ctrs.Items {
		o := object("container", containerName(c), c.Labels)
		o.State = string(c.State)
		o.Running = c.State == container.StateRunning
		objs = append(objs, o)
	}
	nets, err := cli.NetworkList(ctx, client.NetworkListOptions{Filters: f})
	if err != nil {
		return nil, fmt.Errorf("list networks: %w", err)
	}
	for _, n := range nets.Items {
		objs = append(objs, object("network", n.Name, n.Labels))
	}
	return objs, nil
}

func object(kind, name string, labels map[string]string) Object {
	pid, _ := strconv.Atoi(labels[LabelPID]) //nolint:errcheck // no pid is 0: owner unknown
	return Object{Kind: kind, Name: name, RunID: labels[LabelRun], Host: labels[LabelHost], PID: pid}
}

// Run is one run's container, as List reports it.
type Run struct {
	ID, Container, State string
}

// List reports every run whose container is still on the docker host.
func List(ctx context.Context) ([]Run, error) {
	objs, err := Objects(ctx)
	if err != nil {
		return nil, err
	}
	var runs []Run
	for _, o := range objs {
		if o.Kind == "container" {
			runs = append(runs, Run{ID: o.RunID, Container: o.Name, State: o.State})
		}
	}
	return runs, nil
}

func containerName(c container.Summary) string {
	if len(c.Names) > 0 {
		return strings.TrimPrefix(c.Names[0], "/")
	}
	return c.ID[:12]
}
