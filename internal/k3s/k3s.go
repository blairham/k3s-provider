// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package k3s runs one k3s server in one docker container, through
// testcontainers-go, and removes it again.
//
// Each run gets a docker network of its own with a fixed subnet, and the
// container a fixed IP on it and a fixed host port for the API server. On the
// default bridge a restarted container can come back with another IP, and the
// k3s server then exits right after logging "NodeIPs changed".
//
// Everything carries the run's label, so Remove finds it from the run id
// alone, and testcontainers' session label, so its reaper (Ryuk) removes it
// when the process that started it dies without tearing down.
package k3s

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"time"

	cerrdefs "github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
	"github.com/testcontainers/testcontainers-go"
	tclog "github.com/testcontainers/testcontainers-go/log"
	"github.com/testcontainers/testcontainers-go/wait"
)

// Image is the pinned k3s server image. Renovate moves it.
const Image = "rancher/k3s:v1.37.4-k3s1@sha256:df13d70f3ae9f8b4fc60516ef6c78d6f7da7367e41016611ed9a7f2e9b804f9a"

// Labels on everything a run creates.
const (
	// LabelRun holds the run id.
	LabelRun = "io.github.blairham.k3s-provider.run"
	// LabelManaged marks the provider's own objects, for List.
	LabelManaged = "io.github.blairham.k3s-provider"
)

const (
	apiPort        = "6443/tcp"
	kubeconfigPath = "/etc/rancher/k3s/k3s.yaml"
	startTimeout   = 5 * time.Minute
	// The fixed subnets are /24s of 10.213.0.0/16, starting at one the run id
	// picks, so concurrent runs rarely try the same one first.
	subnetTries = 256
)

// Name is what a run's container and network are called.
func Name(runID string) string { return "k3s-provider-" + runID }

// Cluster is a started k3s server.
type Cluster struct {
	IP         netip.Addr
	Name       string
	Kubeconfig []byte
	HostPort   int
}

// Server is the API server's address from the host.
func (c *Cluster) Server() string { return "https://127.0.0.1:" + strconv.Itoa(c.HostPort) }

// Start creates the run's network and starts k3s on it, and returns once the
// server says its node controller is in sync. On an error, what it created
// is left for Remove: Teardown always follows a Provision.
func Start(ctx context.Context, runID, image string, logf func(string)) (*Cluster, error) {
	if image == "" {
		image = Image
	}
	cli, err := dockerClient(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = cli.Close() }() //nolint:errcheck // a docker client's Close fails only on an idle connection

	name := Name(runID)
	labels := testcontainers.GenericLabels()
	labels[LabelRun] = runID
	labels[LabelManaged] = "true"

	subnet, err := createNetwork(ctx, cli, name, runID, labels)
	if err != nil {
		return nil, err
	}
	ip := subnet.Addr().Next().Next() // .1 is the gateway
	port, err := freePort(ctx)
	if err != nil {
		return nil, err
	}
	logf(fmt.Sprintf("starting %s on network %s (%s), API on 127.0.0.1:%d", image, name, ip, port))

	ctr, err := testcontainers.Run(ctx, image,
		testcontainers.WithName(name),
		testcontainers.WithLabels(map[string]string{LabelRun: runID, LabelManaged: "true"}),
		testcontainers.WithCmd(
			"server",
			"--disable=traefik",
			"--disable=metrics-server",
			"--tls-san=127.0.0.1",
			"--tls-san=localhost",
		),
		testcontainers.WithEnv(map[string]string{"K3S_KUBECONFIG_MODE": "600"}),
		testcontainers.WithTmpfs(map[string]string{"/run": "", "/var/run": ""}),
		testcontainers.WithExposedPorts(apiPort),
		testcontainers.WithHostConfigModifier(func(hc *container.HostConfig) {
			hc.Privileged = true
			hc.PortBindings = network.PortMap{
				network.MustParsePort(apiPort): {{HostIP: netip.MustParseAddr("127.0.0.1"), HostPort: strconv.Itoa(port)}},
			}
		}),
		testcontainers.CustomizeRequestOption(func(req *testcontainers.GenericContainerRequest) error {
			req.Networks = []string{name}
			return nil
		}),
		testcontainers.WithEndpointSettingsModifier(func(s map[string]*network.EndpointSettings) {
			if es := s[name]; es != nil {
				es.IPAMConfig = &network.EndpointIPAMConfig{IPv4Address: ip}
			}
		}),
		testcontainers.WithWaitStrategy(
			wait.ForLog(".*Node controller sync successful.*").AsRegexp().WithStartupTimeout(startTimeout),
		),
	)
	if err != nil {
		return nil, fmt.Errorf("start k3s: %w", err)
	}
	rc, err := ctr.CopyFileFromContainer(ctx, kubeconfigPath)
	if err != nil {
		return nil, fmt.Errorf("read k3s's kubeconfig: %w", err)
	}
	defer func() { _ = rc.Close() }() //nolint:errcheck // read in full; the read error is the one to report
	kc, err := io.ReadAll(rc)
	if err != nil {
		return nil, fmt.Errorf("read k3s's kubeconfig: %w", err)
	}
	return &Cluster{Name: name, IP: ip, HostPort: port, Kubeconfig: kc}, nil
}

// dockerClient connects to the docker daemon the docker CLI uses.
func dockerClient(ctx context.Context) (*testcontainers.DockerClient, error) {
	// testcontainers prints a banner and every step to stderr; the provider
	// reports its own steps and returns errors instead.
	tclog.SetDefault(tclog.NewNoopLogger())
	if _, err := UseDockerCLIContext(); err != nil {
		return nil, fmt.Errorf("docker: %w", err)
	}
	cli, err := testcontainers.NewDockerClientWithOpts(ctx)
	if err != nil {
		return nil, fmt.Errorf("docker: %w", err)
	}
	return cli, nil
}

// createNetwork creates the run's bridge network on the first free /24 and
// returns its subnet.
func createNetwork(
	ctx context.Context, cli *testcontainers.DockerClient, name, runID string, labels map[string]string,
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
// error, so it is idempotent.
func Remove(ctx context.Context, runID string) ([]string, error) {
	cli, err := dockerClient(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = cli.Close() }() //nolint:errcheck // a docker client's Close fails only on an idle connection
	f := client.Filters{}.Add("label", LabelRun+"="+runID)

	var removed []string
	var errs []error
	ctrs, err := cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: f})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	for _, c := range ctrs.Items {
		_, rerr := cli.ContainerRemove(ctx, c.ID, client.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
		if rerr != nil && !cerrdefs.IsNotFound(rerr) {
			errs = append(errs, fmt.Errorf("remove container %s: %w", containerName(c), rerr))
			continue
		}
		removed = append(removed, "container "+containerName(c))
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

// Run is one run's container, as List reports it.
type Run struct {
	ID, Container, State string
}

// List reports every run whose container is still on the docker host.
func List(ctx context.Context) ([]Run, error) {
	cli, err := dockerClient(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = cli.Close() }() //nolint:errcheck // a docker client's Close fails only on an idle connection
	ctrs, err := cli.ContainerList(ctx, client.ContainerListOptions{
		All:     true,
		Filters: client.Filters{}.Add("label", LabelManaged+"=true"),
	})
	if err != nil {
		return nil, fmt.Errorf("list containers: %w", err)
	}
	runs := make([]Run, 0, len(ctrs.Items))
	for _, c := range ctrs.Items {
		runs = append(runs, Run{ID: c.Labels[LabelRun], Container: containerName(c), State: string(c.State)})
	}
	return runs, nil
}

func containerName(c container.Summary) string {
	if len(c.Names) > 0 {
		return strings.TrimPrefix(c.Names[0], "/")
	}
	return c.ID[:12]
}
