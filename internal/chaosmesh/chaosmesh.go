// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package chaosmesh installs a pinned Chaos Mesh into a run's k3s cluster
// through Helm's Go SDK: no helm binary, no script. The cluster is the run's
// own and new, so this is a first install every time and nothing is ever
// uninstalled: the cluster goes with the run.
//
// It is a trimmed copy of kind-compose-provider's internal/chaosmesh (the
// same chart, version and Helm settings), which is internal to that module.
// What differs is k3s's containerd socket, and that there is no upgrade path
// and no PodSecurity refusal to watch for: nobody else installs into a run's
// cluster, and k3s enforces no PodSecurity level by default.
package chaosmesh

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"helm.sh/helm/v4/pkg/action"
	"helm.sh/helm/v4/pkg/chart/loader"
	"helm.sh/helm/v4/pkg/cli"
	"helm.sh/helm/v4/pkg/kube"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// The pinned install, kind-compose-provider's. 2.8.10 is the first release
// whose arm64 chaos-daemon ships an arm64 toda; before it, IOChaos could not
// inject on arm64 nodes at all.
const (
	DefaultVersion = "2.8.10"
	Release        = "chaos-mesh"
	Namespace      = "chaos-mesh"
	repoURL        = "https://charts.chaos-mesh.org"
	chartName      = "chaos-mesh"
	timeout        = 5 * time.Minute
)

// SocketPath is k3s's containerd socket. It is not containerd's default, so
// a chaos-daemon left at the chart's default finds no runtime and cannot
// reach a container to kill or stress.
const SocketPath = "/run/k3s/containerd/containerd.sock"

// Values are the chart values: k3s's containerd, one controller where the
// chart runs three for availability (a run's cluster is one node, and lives
// minutes), and no dashboard.
func Values() map[string]any {
	return map[string]any{
		"controllerManager": map[string]any{"replicaCount": 1},
		"chaosDaemon": map[string]any{
			"runtime":    "containerd",
			"socketPath": SocketPath,
		},
		"dashboard": map[string]any{"create": false},
	}
}

// Cluster is where to install: always an explicit kubeconfig and context.
type Cluster struct {
	Kubeconfig string
	Context    string
}

// Install installs Chaos Mesh version into c and waits until it is ready.
// Helm's chart cache and repository file live under cacheDir, never in the
// user's Helm config, so the chart is downloaded once, not once per run.
func Install(ctx context.Context, c Cluster, version, cacheDir string) error {
	if c.Context == "" {
		return errors.New("chaos-mesh: no kube context; refusing to use the current one")
	}
	if version == "" {
		version = DefaultVersion
	}
	settings := cli.New()
	settings.KubeConfig, settings.KubeContext = c.Kubeconfig, c.Context
	settings.RepositoryConfig = filepath.Join(cacheDir, "repositories.yaml")
	settings.RepositoryCache = filepath.Join(cacheDir, "repository")
	settings.RegistryConfig = filepath.Join(cacheDir, "registry.json")
	settings.SetNamespace(Namespace)
	if err := os.MkdirAll(settings.RepositoryCache, 0o750); err != nil {
		return err
	}
	cfg := action.NewConfiguration()
	if err := cfg.Init(settings.RESTClientGetter(), Namespace, "secret"); err != nil {
		return fmt.Errorf("chaos-mesh: helm on %s: %w", c.Context, err)
	}
	locate := action.ChartPathOptions{RepoURL: repoURL, Version: version}
	path, err := locate.LocateChart(chartName, settings)
	if err != nil {
		return fmt.Errorf("chaos-mesh %s: fetch chart: %w", version, err)
	}
	ch, err := loader.Load(path)
	if err != nil {
		return fmt.Errorf("chaos-mesh %s: load chart: %w", version, err)
	}
	in := action.NewInstall(cfg)
	in.ReleaseName, in.Namespace, in.CreateNamespace = Release, Namespace, true
	in.WaitStrategy, in.Timeout = kube.StatusWatcherStrategy, timeout
	if _, err := in.RunWithContext(ctx, ch, Values()); err != nil {
		if ctx.Err() == nil {
			err = explain(ctx, settings, err)
		}
		return fmt.Errorf("chaos-mesh %s: install on %s: %w", version, c.Context, err)
	}
	return nil
}

// explain adds why each Chaos Mesh pod that is not ready is not to a failed
// install's error: Helm's own says only that the wait ran out.
func explain(ctx context.Context, settings *cli.EnvSettings, err error) error {
	rc, cerr := settings.RESTClientGetter().ToRESTConfig()
	if cerr != nil {
		return err
	}
	cs, cerr := kubernetes.NewForConfig(rc)
	if cerr != nil {
		return err
	}
	if why := Stuck(ctx, cs, Namespace); len(why) > 0 {
		return fmt.Errorf("%w; not ready: %s", err, strings.Join(why, "; "))
	}
	return err
}

// Stuck says why each pod in ns that is not Ready is not: its first waiting
// container's reason, else its phase.
func Stuck(ctx context.Context, cs kubernetes.Interface, ns string) []string {
	pods, err := cs.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return []string{"listing pods: " + err.Error()}
	}
	var why []string
	for i := range pods.Items {
		p := &pods.Items[i]
		if ready(p) {
			continue
		}
		if r := waiting(p); r != "" {
			why = append(why, p.Name+": "+r)
			continue
		}
		why = append(why, p.Name+": "+string(p.Status.Phase))
	}
	sort.Strings(why)
	return why
}

func ready(p *corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func waiting(p *corev1.Pod) string {
	for _, s := range append(p.Status.InitContainerStatuses, p.Status.ContainerStatuses...) {
		w := s.State.Waiting
		if w == nil || w.Reason == "ContainerCreating" || w.Reason == "PodInitializing" {
			continue
		}
		if m := strings.TrimSpace(w.Message); m != "" {
			if len(m) > 300 {
				m = m[:300] + "..."
			}
			return w.Reason + ": " + m
		}
		return w.Reason
	}
	return ""
}
