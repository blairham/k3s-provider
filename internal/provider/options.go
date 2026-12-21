// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Option keys (chaos-lab's -provider-opt key=value). Unknown keys are an
// error, so a typo never silently does nothing.
const (
	optImage     = "image"      // the k3s server image
	optManifest  = "manifest"   // manifests to apply into the run's namespace, comma-separated
	optChaosMesh = "chaos-mesh" // install Chaos Mesh: true (default) or false
	optCMVersion = "chaos-mesh-version"
	optProm      = "prometheus"          // install Prometheus: true (default) or false
	optPromAt    = "prometheus-endpoint" // a Prometheus to read instead: <ns>/<service>:<port> or a URL
	optServices  = "services"            // a kind-aws config: its rds, elasticache and msk stand-ins
	optKindAWS   = "kind-aws"            // a kind-aws binary to run instead of the pinned one
	optFile      = "file"                // compose files to deploy with kind-compose, comma-separated
	optKC        = "kind-compose"        // the kind-compose binary
	prefSelector = "component."          // component.<name>=<key>=<value>[,<key>=<value>...]
	prefWorkload = "workload."           // workload.<name>=Deployment/<name> or StatefulSet/<name>
	prefHTTPPort = "http-port."          // http-port.<name>=8080
	prefReady    = "ready-path."
	prefCtr      = "container."
)

// component is what the options say about one component.
type component struct {
	selector                   map[string]string
	workloadKind, workloadName string
	readyPath, container       string
	httpPort                   int32
	// httpTLS is the HTTP port serving TLS (a rig's tls knob).
	httpTLS bool
}

// options are a run's parsed provider options.
type options struct {
	components map[string]*component
	// kafkaBrokers are a rig's Kafka brokers, the kafka endpoint when the
	// run's services hand over none.
	kafkaBrokers []string
	image        string
	chaosMeshVer string
	promEndpoint string
	services     string
	kindAWS      string
	kindCompose  string
	manifests    []string
	files        []string
	chaosMesh    bool
	prometheus   bool
}

// parseOptions reads opts. Relative paths are resolved against base.
func parseOptions(opts map[string]string, base string) (options, error) {
	o := options{
		components:  map[string]*component{},
		chaosMesh:   true,
		prometheus:  true,
		kindAWS:     "", // the kind-aws internal/kindaws pins, through kind-compose
		kindCompose: "kind-compose",
	}
	keys := make([]string, 0, len(opts))
	for k := range opts {
		keys = append(keys, k)
	}
	// component.<name> first, so the per-component keys find their component.
	sort.Slice(keys, func(i, j int) bool {
		si, sj := strings.HasPrefix(keys[i], prefSelector), strings.HasPrefix(keys[j], prefSelector)
		if si != sj {
			return si
		}
		return keys[i] < keys[j]
	})
	for _, k := range keys {
		if err := o.set(k, opts[k], base); err != nil {
			return o, err
		}
	}
	return o, nil
}

// set applies one option.
func (o *options) set(k, v, base string) error {
	switch k {
	case optImage:
		o.image = v
	case optChaosMesh, optProm:
		b, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("provider option %s=%q: want true or false", k, v)
		}
		*map[string]*bool{optChaosMesh: &o.chaosMesh, optProm: &o.prometheus}[k] = b
	case optPromAt:
		o.promEndpoint = v
	case optCMVersion:
		o.chaosMeshVer = v
	case optManifest:
		o.manifests = paths(v, base)
	case optFile:
		o.files = paths(v, base)
	case optKC:
		o.kindCompose = v
	case optServices:
		o.services = abs(v, base)
	case optKindAWS:
		o.kindAWS = v
	default:
		return o.setPerComponent(k, v)
	}
	return nil
}

// paths reads a comma-separated list of paths, resolved against base.
func paths(v, base string) []string {
	var out []string
	for f := range strings.SplitSeq(v, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, abs(f, base))
		}
	}
	return out
}

// abs is p, resolved against base; "" stays "".
func abs(p, base string) string {
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(base, p)
}

// setPerComponent applies component.<name> and the keys that refine it.
func (o *options) setPerComponent(k, v string) error {
	if name, ok := strings.CutPrefix(k, prefSelector); ok && name != "" {
		sel, err := parseSelector(v)
		if err != nil {
			return fmt.Errorf("provider option %s=%q: %w", k, v, err)
		}
		o.components[name] = &component{selector: sel}
		return nil
	}
	for _, pref := range []string{prefWorkload, prefHTTPPort, prefReady, prefCtr} {
		name, ok := strings.CutPrefix(k, pref)
		if !ok || name == "" {
			continue
		}
		c := o.components[name]
		// A compose service's port and ready path need no selector: which
		// services there are is known once the project is read.
		if c == nil && (pref == prefHTTPPort || pref == prefReady) {
			c = o.component(name)
		}
		if c == nil {
			return fmt.Errorf("provider option %s: no %s%s=<selector> names that component", k, prefSelector, name)
		}
		return c.set(pref, k, v)
	}
	return fmt.Errorf("unknown provider option %q (known: %s)", k, strings.Join(knownOptions, ", "))
}

func (c *component) set(pref, k, v string) error {
	switch pref {
	case prefWorkload:
		kind, name, ok := strings.Cut(v, "/")
		if !ok || name == "" || (kind != "Deployment" && kind != "StatefulSet") {
			return fmt.Errorf("provider option %s=%q: want Deployment/<name> or StatefulSet/<name>", k, v)
		}
		c.workloadKind, c.workloadName = kind, name
	case prefHTTPPort:
		n, err := strconv.ParseInt(v, 10, 32)
		if err != nil || n <= 0 || n > 65535 {
			return fmt.Errorf("provider option %s=%q: want a port number", k, v)
		}
		c.httpPort = int32(n)
	case prefReady:
		c.readyPath = v
	case prefCtr:
		c.container = v
	}
	return nil
}

// parseSelector reads key=value[,key=value...].
func parseSelector(s string) (map[string]string, error) {
	sel := map[string]string{}
	for kv := range strings.SplitSeq(s, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(kv), "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("want a pod label selector, key=value[,key=value...]")
		}
		sel[k] = v
	}
	return sel, nil
}

var knownOptions = []string{
	optImage, optManifest, optChaosMesh, optCMVersion, optProm, optPromAt,
	optServices, optKindAWS, optFile, optKC,
	prefSelector + "<name>", prefWorkload + "<name>", prefHTTPPort + "<name>", prefReady + "<name>", prefCtr + "<name>",
}
