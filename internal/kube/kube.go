// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package kube is what the provider does inside a run's cluster: wait for
// the API server and a Ready node, make the run's namespace, apply manifests
// into it, and wait until its workloads are ready.
package kube

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
)

// FieldManager is the provider's server-side apply identity.
const FieldManager = "k3s-provider"

const poll = time.Second

// Client reaches one cluster.
type Client struct {
	CS     kubernetes.Interface
	Dyn    dynamic.Interface
	Mapper meta.RESTMapper
}

// New returns a Client for rc.
func New(rc *rest.Config) (*Client, error) {
	cs, err := kubernetes.NewForConfig(rc)
	if err != nil {
		return nil, err
	}
	dyn, err := dynamic.NewForConfig(rc)
	if err != nil {
		return nil, err
	}
	mapper := restmapper.NewDeferredDiscoveryRESTMapper(memory.NewMemCacheClient(cs.Discovery()))
	return &Client{CS: cs, Dyn: dyn, Mapper: mapper}, nil
}

// Clientset is the typed client.
func (c *Client) Clientset() kubernetes.Interface { return c.CS }

// WaitAPI waits until the API server answers and a node is Ready.
func (c *Client) WaitAPI(ctx context.Context, timeout time.Duration) error {
	var last error
	err := wait.PollUntilContextTimeout(ctx, poll, timeout, true, func(ctx context.Context) (bool, error) {
		var ready bool
		ready, last = c.nodeReady(ctx)
		return ready, nil
	})
	if err != nil {
		return fmt.Errorf("API server not ready after %s: %w", timeout, errors.Join(err, last))
	}
	return nil
}

// nodeReady reports whether a node is Ready, and otherwise why not.
func (c *Client) nodeReady(ctx context.Context) (bool, error) {
	nodes, err := c.CS.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, err
	}
	for i := range nodes.Items {
		for _, cond := range nodes.Items[i].Status.Conditions {
			if cond.Type == corev1.NodeReady && cond.Status == corev1.ConditionTrue {
				return true, nil
			}
		}
	}
	return false, errors.New("no node is Ready yet")
}

// EnsureNamespace creates ns if it is missing and waits for its default
// service account, without which no pod can be created in it.
func (c *Client) EnsureNamespace(ctx context.Context, ns string, timeout time.Duration) error {
	_, err := c.CS.CoreV1().Namespaces().Create(ctx,
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("create namespace %s: %w", ns, err)
	}
	err = wait.PollUntilContextTimeout(ctx, poll, timeout, true, func(ctx context.Context) (bool, error) {
		_, gerr := c.CS.CoreV1().ServiceAccounts(ns).Get(ctx, "default", metav1.GetOptions{})
		return gerr == nil, nil
	})
	if err != nil {
		return fmt.Errorf("namespace %s has no default service account after %s: %w", ns, timeout, err)
	}
	return nil
}

// Decode splits a manifest of one or more YAML or JSON documents into
// objects, skipping empty documents.
func Decode(manifest []byte) ([]*unstructured.Unstructured, error) {
	d := utilyaml.NewYAMLOrJSONDecoder(bytes.NewReader(manifest), 4096)
	var objs []*unstructured.Unstructured
	for {
		var m map[string]any
		if err := d.Decode(&m); err != nil {
			if errors.Is(err, io.EOF) {
				return objs, nil
			}
			return nil, err
		}
		if len(m) == 0 {
			continue
		}
		u := &unstructured.Unstructured{Object: m}
		if u.GetKind() == "" || u.GetAPIVersion() == "" {
			return nil, fmt.Errorf("document %d has no apiVersion or kind", len(objs)+1)
		}
		objs = append(objs, u)
	}
}

// Apply server-side applies objs, putting namespaced objects that name no
// namespace into ns. The cluster is the run's own, so conflicts are forced.
func (c *Client) Apply(ctx context.Context, ns string, objs []*unstructured.Unstructured) error {
	for _, u := range objs {
		gvk := u.GroupVersionKind()
		m, err := c.Mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		if err != nil {
			return fmt.Errorf("%s %s: %w", gvk.Kind, u.GetName(), err)
		}
		var ri dynamic.ResourceInterface = c.Dyn.Resource(m.Resource)
		if m.Scope.Name() == meta.RESTScopeNameNamespace {
			if u.GetNamespace() == "" {
				u.SetNamespace(ns)
			}
			ri = c.Dyn.Resource(m.Resource).Namespace(u.GetNamespace())
		}
		body, err := u.MarshalJSON()
		if err != nil {
			return err
		}
		force := true
		if _, err := ri.Patch(ctx, u.GetName(), types.ApplyPatchType, body,
			metav1.PatchOptions{FieldManager: FieldManager, Force: &force}); err != nil {
			return fmt.Errorf("apply %s %s: %w", gvk.Kind, u.GetName(), err)
		}
	}
	return nil
}

// WaitWorkloads waits until every Deployment, StatefulSet and DaemonSet in
// ns has rolled out and is ready.
func (c *Client) WaitWorkloads(ctx context.Context, ns string, timeout time.Duration) error {
	var pending []string
	err := wait.PollUntilContextTimeout(ctx, poll, timeout, true, func(ctx context.Context) (bool, error) {
		var err error
		pending, err = c.notReady(ctx, ns)
		return err == nil && len(pending) == 0, nil
	})
	if err != nil {
		return fmt.Errorf("not ready after %s: %s: %w", timeout, strings.Join(pending, ", "), err)
	}
	return nil
}

// WaitScraped waits until the Prometheus behind a Service port holds a
// container's CPU: ready is not scraped, and a reader that asks before the
// first scrape finds nothing.
func (c *Client) WaitScraped(ctx context.Context, ns, svc, port string, timeout time.Duration) error {
	var last error
	err := wait.PollUntilContextTimeout(ctx, poll, timeout, true, func(ctx context.Context) (bool, error) {
		body, qerr := c.CS.CoreV1().Services(ns).ProxyGet("http", svc, port, "/api/v1/query",
			map[string]string{"query": `container_cpu_usage_seconds_total{container!=""}`}).DoRaw(ctx)
		if qerr == nil {
			qerr = hasSamples(body)
		}
		last = qerr
		return qerr == nil, nil
	})
	if err != nil {
		return fmt.Errorf("prometheus %s/%s holds no container CPU after %s: %w", ns, svc, timeout, errors.Join(err, last))
	}
	return nil
}

// hasSamples is nil when a Prometheus query response holds a result.
func hasSamples(body []byte) error {
	var r struct {
		Data struct {
			Result []json.RawMessage `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &r); err != nil {
		return err
	}
	if len(r.Data.Result) == 0 {
		return errors.New("no container CPU samples yet")
	}
	return nil
}

// notReady lists the workloads in ns that are not ready yet.
func (c *Client) notReady(ctx context.Context, ns string) ([]string, error) {
	var out []string
	for _, f := range []func(context.Context, string) ([]string, error){
		c.deploymentsNotReady, c.statefulSetsNotReady, c.daemonSetsNotReady,
	} {
		names, err := f(ctx, ns)
		if err != nil {
			return nil, err
		}
		out = append(out, names...)
	}
	slices.Sort(out)
	return out, nil
}

func (c *Client) deploymentsNotReady(ctx context.Context, ns string) ([]string, error) {
	deps, err := c.CS.AppsV1().Deployments(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, d := range deps.Items {
		want := int32(1)
		if d.Spec.Replicas != nil {
			want = *d.Spec.Replicas
		}
		s := d.Status
		if s.ObservedGeneration < d.Generation || s.UpdatedReplicas < want || s.AvailableReplicas < want ||
			s.Replicas > want {
			out = append(out, "Deployment/"+d.Name)
		}
	}
	return out, nil
}

func (c *Client) statefulSetsNotReady(ctx context.Context, ns string) ([]string, error) {
	sts, err := c.CS.AppsV1().StatefulSets(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, s := range sts.Items {
		want := int32(1)
		if s.Spec.Replicas != nil {
			want = *s.Spec.Replicas
		}
		if s.Status.ObservedGeneration < s.Generation || s.Status.ReadyReplicas < want {
			out = append(out, "StatefulSet/"+s.Name)
		}
	}
	return out, nil
}

func (c *Client) daemonSetsNotReady(ctx context.Context, ns string) ([]string, error) {
	dss, err := c.CS.AppsV1().DaemonSets(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, d := range dss.Items {
		if d.Status.ObservedGeneration < d.Generation || d.Status.NumberReady < d.Status.DesiredNumberScheduled {
			out = append(out, "DaemonSet/"+d.Name)
		}
	}
	return out, nil
}
