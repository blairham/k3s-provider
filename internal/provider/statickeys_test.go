// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/blairham/k3s-provider/internal/kube"
)

const keysManifest = `apiVersion: apps/v1
kind: Deployment
metadata: {name: sync}
spec:
  template:
    spec:
      serviceAccountName: data-sync
      containers:
        - name: app
          image: nginx
          env: [{name: AWS_REGION, value: us-west-2}]
        - {name: side, image: busybox}
---
apiVersion: v1
kind: Pod
metadata: {name: plain}
spec:
  containers: [{name: app, image: nginx}]
---
apiVersion: batch/v1
kind: CronJob
metadata: {name: elsewhere, namespace: other}
spec:
  jobTemplate:
    spec:
      template:
        spec:
          serviceAccountName: data-sync
          containers: [{name: app, image: nginx}]
`

func keysFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "kind-aws.yml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// envOf is the environment of every container at path in u.
func envOf(t *testing.T, u *unstructured.Unstructured, path ...string) []corev1.EnvVar {
	t.Helper()
	cs, _, err := unstructured.NestedSlice(u.Object, path...)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(cs)
	if err != nil {
		t.Fatal(err)
	}
	var containers []corev1.Container
	if err := json.Unmarshal(b, &containers); err != nil {
		t.Fatal(err)
	}
	var out []corev1.EnvVar
	for _, c := range containers {
		out = append(out, c.Env...)
	}
	return out
}

// A pod template running as an entry's ServiceAccount, in the run's
// namespace, gets the entry's keys from kind-aws-iam in every container, and
// the run's STS, S3 and region where the container sets none. Other pods, and
// an object in another namespace (which cannot read the run's Secret), keep
// theirs.
func TestManifestsGetTheStaticKeys(t *testing.T) {
	objs, err := kube.Decode([]byte(keysManifest))
	if err != nil {
		t.Fatal(err)
	}
	f, sas, err := readServicesKeys(keysFile(t,
		"s3: {buckets: [b]}\npodIdentity:\n  - {namespace: app, serviceAccount: data-sync, roleArn: r}\n"))
	if err != nil {
		t.Fatal(err)
	}
	n, err := giveStaticKeys(objs, "run-1", f, sas)
	if err != nil || n != 1 {
		t.Fatalf("changed %d, %v; want the Deployment only", n, err)
	}
	byName := map[string][]corev1.EnvVar{}
	for _, e := range envOf(t, objs[0], "spec", "template", "spec", "containers") {
		byName[e.Name] = append(byName[e.Name], e)
	}
	if r := byName["AWS_REGION"]; len(r) != 2 || r[0].Value != "us-west-2" || r[1].Value != "us-east-1" {
		t.Errorf("AWS_REGION: %v; want the container's own kept, the default on the other", r)
	}
	for _, k := range []string{"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"} {
		if len(byName[k]) != 2 {
			t.Fatalf("%s in %d containers, want 2", k, len(byName[k]))
		}
		vf := byName[k][0].ValueFrom
		if vf == nil || vf.SecretKeyRef == nil || vf.SecretKeyRef.Name != "kind-aws-iam" ||
			vf.SecretKeyRef.Key != "run-1.data-sync."+k {
			t.Errorf("%s from %+v", k, vf)
		}
	}
	s3, sts := byName["AWS_ENDPOINT_URL_S3"], byName["AWS_ENDPOINT_URL_STS"]
	if len(s3) == 0 || s3[0].Value != "http://s3.run-1.svc.cluster.local:8333" ||
		len(sts) == 0 || sts[0].Value != "http://sts.run-1.svc.cluster.local" {
		t.Errorf("endpoints: %v %v", s3, sts)
	}
	if e := envOf(t, objs[1], "spec", "containers"); len(e) != 0 {
		t.Errorf("a pod with no entry's ServiceAccount got %v", e)
	}
	if e := envOf(t, objs[2], "spec", "jobTemplate", "spec", "template", "spec", "containers"); len(e) != 0 {
		t.Errorf("an object in another namespace got %v", e)
	}
}

// Keys exist only with s3: or an RDS instance with IAM authentication.
func TestNoKeysWithoutS3OrRDSIAM(t *testing.T) {
	objs, err := kube.Decode([]byte(keysManifest))
	if err != nil {
		t.Fatal(err)
	}
	f, sas, err := readServicesKeys(keysFile(t,
		"rds: [{endpoint: e, iamDatabaseAuthenticationEnabled: false}]\npodIdentity:\n  - {serviceAccount: data-sync}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := giveStaticKeys(objs, "run-1", f, sas); n != 0 {
		t.Errorf("changed %d templates with no keys to give", n)
	}
	_, sas, _ = readServicesKeys(keysFile(t,
		"rds: [{endpoint: e, iamDatabaseAuthenticationEnabled: true}]\npodIdentity:\n  - {serviceAccount: data-sync}\n"))
	if len(sas) != 1 {
		t.Errorf("an RDS instance with IAM makes keys; got %v", sas)
	}
}
