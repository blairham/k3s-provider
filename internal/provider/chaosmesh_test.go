// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"reflect"
	"testing"

	"github.com/blairham/kind-compose-provider/pkg/chaosmesh"
)

// A run's Chaos Mesh is installed with the values k3s-provider used before it
// shared kind-compose-provider's package: k3s's containerd socket, one
// controller, no dashboard, the daemon on the (one) node.
func TestChaosMeshValuesAreK3ss(t *testing.T) {
	o := chaosMeshOptions("", "/cache")
	want := map[string]any{
		"controllerManager": map[string]any{"replicaCount": 1},
		"chaosDaemon":       map[string]any{"runtime": "containerd", "socketPath": "/run/k3s/containerd/containerd.sock"},
		"dashboard":         map[string]any{"create": false},
	}
	if got := chaosmesh.Values(o); !reflect.DeepEqual(got, want) {
		t.Errorf("values = %v, want %v", got, want)
	}
	if o.CacheDir != "/cache" {
		t.Errorf("cache dir %q", o.CacheDir)
	}
}
