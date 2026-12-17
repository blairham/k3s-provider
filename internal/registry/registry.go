// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package registry is the image registry inside a run's cluster, installed
// only when the run's compose project builds images: kind-compose deploys to
// an existing cluster by pushing what it built, so the run needs somewhere to
// push to that the cluster pulls from.
package registry

import _ "embed"

// Namespace is where it runs.
const Namespace = "k3s-provider-registry"

// Manifest is the Kubernetes manifest.
//
//go:embed registry.yaml
var Manifest []byte
