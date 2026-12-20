// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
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
	env := []map[string]any{
		{keyName: "AWS_ENDPOINT_URL_STS", keyValue: "http://sts." + ns + ".svc.cluster.local"},
		{keyName: "AWS_REGION", keyValue: f.Region},
	}
	if f.S3 != nil {
		env = append(env, map[string]any{
			keyName: "AWS_ENDPOINT_URL_S3", keyValue: fmt.Sprintf("http://s3.%s.svc.cluster.local:%d", ns, f.S3.Port),
		})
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
