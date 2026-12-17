// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package kubeconfig turns k3s's own kubeconfig into one for a run, and adds
// the run's context to the user's kubeconfig and takes it out again, as
// kubectl config would: under kubectl's lock, in the file $KUBECONFIG (else
// ~/.kube/config) names, and never changing the current context.
package kubeconfig

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/clientcmd/api"
)

// ForRun reads k3s's kubeconfig (one cluster, user and context, all
// "default") and returns it with every entry named name, the context current
// and the cluster at server.
func ForRun(raw []byte, name, server string) (*api.Config, error) {
	in, err := clientcmd.Load(raw)
	if err != nil {
		return nil, fmt.Errorf("k3s kubeconfig: %w", err)
	}
	if len(in.Clusters) != 1 || len(in.AuthInfos) != 1 {
		return nil, fmt.Errorf("k3s kubeconfig: want one cluster and one user, have %d and %d",
			len(in.Clusters), len(in.AuthInfos))
	}
	out := api.NewConfig()
	for _, c := range in.Clusters {
		c = c.DeepCopy()
		c.Server = server
		c.LocationOfOrigin = ""
		out.Clusters[name] = c
	}
	for _, u := range in.AuthInfos {
		u = u.DeepCopy()
		u.LocationOfOrigin = ""
		out.AuthInfos[name] = u
	}
	out.Contexts[name] = &api.Context{Cluster: name, AuthInfo: name}
	out.CurrentContext = name
	return out, nil
}

// Write writes cfg to path, readable by the user only.
func Write(path string, cfg *api.Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := clientcmd.WriteToFile(*cfg, path); err != nil {
		return err
	}
	return os.Chmod(path, 0o600)
}

// ErrExists is returned by Merge when the user's kubeconfig already has a
// cluster, user or context of that name: it is not the run's to overwrite.
var ErrExists = errors.New("already in the kubeconfig")

// Merge adds cfg's cluster, user and context named name to the user's
// kubeconfig and returns the file they went into. The current context stays
// what it was.
func Merge(cfg *api.Config, name string) (string, error) {
	po := clientcmd.NewDefaultPathOptions()
	start, err := po.GetStartingConfig()
	if err != nil {
		return "", fmt.Errorf("read kubeconfig: %w", err)
	}
	if start.Clusters[name] != nil || start.AuthInfos[name] != nil || start.Contexts[name] != nil {
		return "", fmt.Errorf("%s: %w", name, ErrExists)
	}
	next := start.DeepCopy()
	next.Clusters[name] = cfg.Clusters[name]
	next.AuthInfos[name] = cfg.AuthInfos[name]
	next.Contexts[name] = cfg.Contexts[name]
	next.CurrentContext = start.CurrentContext
	if err := clientcmd.ModifyConfig(po, *next, false); err != nil {
		return "", fmt.Errorf("write kubeconfig: %w", err)
	}
	return po.GetDefaultFilename(), nil
}

// Remove takes the cluster, user and context named name out of file, the
// kubeconfig Merge put them in ("" for the user's default). Nothing of that
// name is not an error, so it is idempotent. The current context is cleared
// only if it was this one, which would otherwise name a context that no
// longer exists.
func Remove(name, file string) error {
	po := clientcmd.NewDefaultPathOptions()
	if file != "" {
		po.LoadingRules.ExplicitPath = file
	}
	start, err := po.GetStartingConfig()
	if err != nil {
		return fmt.Errorf("read kubeconfig: %w", err)
	}
	if start.Clusters[name] == nil && start.AuthInfos[name] == nil && start.Contexts[name] == nil {
		return nil
	}
	next := start.DeepCopy()
	delete(next.Clusters, name)
	delete(next.AuthInfos, name)
	delete(next.Contexts, name)
	if next.CurrentContext == name {
		next.CurrentContext = ""
	}
	if err := clientcmd.ModifyConfig(po, *next, false); err != nil {
		return fmt.Errorf("write kubeconfig: %w", err)
	}
	return nil
}
