// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	sdk "github.com/blairham/chaos-lab/sdk/go/provider"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"github.com/blairham/k3s-provider/internal/kc"
)

// k3s has no Pod Identity, so kind-aws gives each podIdentity: entry static
// keys, in the run's kind-aws-iam Secret (<namespace>.<serviceAccount>.
// AWS_ACCESS_KEY_ID and .AWS_SECRET_ACCESS_KEY, the namespace being the run's:
// kindaws.adopting moves every entry there). The manifests cannot name them
// (the namespace is the run id), so the provider hands them over: every
// container of a pod template running as an entry's ServiceAccount gets its
// keys from the Secret, and the run's STS, S3 and region, each only where the
// container does not set it.

// iamKeysSecret is kind-aws's Secret of a services instance's static keys.
const iamKeysSecret = "kind-aws-iam"

// Keys of the unstructured objects these read and write.
const (
	keyName  = "name"
	keySpec  = "spec"
	keyValue = "value"
)

// servicesKeys is what of a services config decides the static keys.
type servicesKeys struct {
	S3 *struct {
		Port int `json:"port"`
	} `json:"s3"`
	Region      string    `json:"region"`
	RDS         []rdsKeys `json:"rds"`
	PodIdentity []struct {
		ServiceAccount string `json:"serviceAccount"`
	} `json:"podIdentity"`
}

// rdsKeys is what of an RDS instance decides the static keys.
type rdsKeys struct {
	IAM bool `json:"iamDatabaseAuthenticationEnabled"`
}

// readServicesKeys reads path with kind-aws's defaults, and the entries'
// ServiceAccounts when kind-aws makes keys for them: only with s3: or an RDS
// instance with IAM authentication.
func readServicesKeys(path string) (servicesKeys, []string, error) {
	var f servicesKeys
	b, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return f, nil, err
	}
	if err := yaml.Unmarshal(b, &f); err != nil {
		return f, nil, fmt.Errorf("%s: %w", path, err)
	}
	if f.Region == "" {
		f.Region = "us-east-1"
	}
	if f.S3 != nil && f.S3.Port == 0 {
		f.S3.Port = 8333
	}
	if f.S3 == nil && !slices.ContainsFunc(f.RDS, func(r rdsKeys) bool { return r.IAM }) {
		return f, nil, nil
	}
	var sas []string
	for _, e := range f.PodIdentity {
		sas = append(sas, e.ServiceAccount)
	}
	return f, sas, nil
}

// giveStaticKeys adds the static keys and the run's endpoints to every pod
// template in objs that runs as one of sas in namespace ns (an object naming
// another namespace cannot read the run's Secret, and is left alone). It
// returns how many templates it changed.
func giveStaticKeys(objs []*unstructured.Unstructured, ns string, f servicesKeys, sas []string) (int, error) {
	run := runEnv(ns, f)
	env := make([]map[string]any, 0, len(run))
	for _, k := range slices.Sorted(maps.Keys(run)) {
		env = append(env, map[string]any{keyName: k, keyValue: run[k]})
	}
	n := 0
	for _, u := range objs {
		if u.GetNamespace() != "" && u.GetNamespace() != ns {
			continue
		}
		path := podSpecPath(u.GetKind())
		if path == nil {
			continue
		}
		spec, ok, err := unstructured.NestedMap(u.Object, path...)
		if err != nil || !ok {
			continue
		}
		sa, _ := spec["serviceAccountName"].(string) //nolint:errcheck // absent: the default
		if !slices.Contains(sas, sa) {
			continue
		}
		keys := []map[string]any{secretEnv("AWS_ACCESS_KEY_ID", ns, sa), secretEnv("AWS_SECRET_ACCESS_KEY", ns, sa)}
		containers, _ := spec["containers"].([]any) //nolint:errcheck // a pod template has containers
		for _, c := range containers {
			if cm, ok := c.(map[string]any); ok {
				addEnv(cm, slices.Concat(keys, env))
			}
		}
		if err := unstructured.SetNestedMap(u.Object, spec, path...); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// secretEnv is name from the entry's key in kind-aws-iam.
func secretEnv(name, ns, sa string) map[string]any {
	return map[string]any{keyName: name, "valueFrom": map[string]any{
		"secretKeyRef": map[string]any{keyName: iamKeysSecret, "key": ns + "." + sa + "." + name},
	}}
}

// addEnv appends each of env the container does not set already.
func addEnv(c map[string]any, env []map[string]any) {
	have, _ := c["env"].([]any) //nolint:errcheck // absent: none
	set := map[string]bool{}
	for _, e := range have {
		if em, ok := e.(map[string]any); ok {
			name, _ := em[keyName].(string) //nolint:errcheck // a container's env has names
			set[name] = true
		}
	}
	for _, e := range env {
		if name, _ := e[keyName].(string); !set[name] { //nolint:errcheck // ours
			have = append(have, e)
		}
	}
	c["env"] = have
}

// podSpecPath is where kind keeps its pod spec, nil for a kind without one.
func podSpecPath(kind string) []string {
	switch kind {
	case "Pod":
		return []string{keySpec}
	case "Deployment", "StatefulSet", "DaemonSet", "ReplicaSet", "Job", "ReplicationController":
		return []string{keySpec, "template", keySpec}
	case "CronJob":
		return []string{keySpec, "jobTemplate", keySpec, "template", keySpec}
	}
	return nil
}

// composeKeysOverride is the compose override for the project m: each service
// whose x-kind-compose serviceAccount is one of sas gets its keys from
// kind-aws-iam by secretEnv (kind-compose v0.9.0), beside the rest of its own
// x-kind-compose, and AWS_ENDPOINT_URL_STS, AWS_ENDPOINT_URL_S3 (with s3:) and
// AWS_REGION, each only where the service does not set it. ns is the run's
// namespace. It returns the override and the services it changes; nil when
// none runs as an entry's.
func composeKeysOverride(m *kc.Model, ns string, f servicesKeys, sas []string) ([]byte, []string, error) {
	env := runEnv(ns, f)
	out := map[string]any{}
	var names []string
	for name, s := range m.Services {
		sa, _ := s.Ext["serviceAccount"].(string) //nolint:errcheck // absent: not an entry's
		if sa == "" || !slices.Contains(sas, sa) {
			continue
		}
		out[name] = serviceKeys(s.Environment, s.Ext, ns+"."+sa+".", env)
		names = append(names, name)
	}
	if len(out) == 0 {
		return nil, nil, nil
	}
	slices.Sort(names)
	b, err := yaml.Marshal(map[string]any{"services": out})
	return b, names, err
}

// runEnv is the run's STS, S3 (with s3:) and region, by variable.
func runEnv(ns string, f servicesKeys) map[string]string {
	env := map[string]string{
		"AWS_ENDPOINT_URL_STS": "http://sts." + ns + ".svc.cluster.local",
		"AWS_REGION":           f.Region,
	}
	if f.S3 != nil {
		env["AWS_ENDPOINT_URL_S3"] = fmt.Sprintf("http://s3.%s.svc.cluster.local:%d", ns, f.S3.Port)
	}
	return env
}

// serviceKeys is one service's override: its own x-kind-compose with the keys
// (prefix names them in kind-aws-iam) added to its secretEnv, and env, each
// only where the service does not set the name already.
func serviceKeys(environment, own map[string]any, prefix string, env map[string]string) map[string]any {
	ext := maps.Clone(own)
	secretEnv := map[string]any{}
	if prev, ok := ext["secretEnv"].(map[string]any); ok {
		secretEnv = maps.Clone(prev)
	}
	for _, k := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"} {
		_, inEnv := environment[k]
		if _, set := secretEnv[k]; !inEnv && !set {
			secretEnv[k] = map[string]string{"secret": iamKeysSecret, "key": prefix + k}
		}
	}
	ext["secretEnv"] = secretEnv
	svcEnv := map[string]string{}
	for k, v := range env {
		if _, set := environment[k]; !set {
			svcEnv[k] = v
		}
	}
	svc := map[string]any{"x-kind-compose": ext}
	if len(svcEnv) > 0 {
		svc["environment"] = svcEnv
	}
	return svc
}

// composeKeys layers the run's static keys override over its compose project,
// last, when a service runs as an entry's ServiceAccount and kind-aws makes
// keys.
func (p *Provider) composeKeys(runID string, proj *composeProject, servicesFile string, pr sdk.Progress) error {
	f, sas, err := readServicesKeys(servicesFile)
	if err != nil || len(sas) == 0 || proj.model == nil {
		return err
	}
	b, names, err := composeKeysOverride(proj.model, runID, f, sas)
	if err != nil || b == nil {
		return err
	}
	path := p.runPath(runID, composeKeysFile)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		return err
	}
	proj.Files = append(proj.Files, path)
	pr.Step(fmt.Sprintf("static keys from %s for service(s) %s, running as a podIdentity entry's ServiceAccount",
		iamKeysSecret, strings.Join(names, ", ")))
	return nil
}
