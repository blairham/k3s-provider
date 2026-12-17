// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package prometheus is the pinned Prometheus a run's cluster gets: it
// scrapes the kubelet's cAdvisor metrics, which chaos-lab reads container CPU
// and memory from.
package prometheus

import _ "embed"

// Where it is in the cluster.
const (
	Namespace = "monitoring"
	Service   = "prometheus"
	Port      = "web"
	// Endpoint is the same, as chaos-lab names an endpoint.
	Endpoint = Namespace + "/" + Service + ":" + Port
)

// Manifest is the Kubernetes manifest.
//
//go:embed prometheus.yaml
var Manifest []byte
