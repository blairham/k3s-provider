// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package services

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
)

const config = `
name: ignored
nodeGroups: [{name: default}]
elasticache:
  - primaryEndpoint: master.cache.abc123.use1.cache.amazonaws.com
    engine: valkey
    engineVersion: "8.0"
    transitEncryptionEnabled: true
    authToken: ${K3SP_TEST_TOKEN}
msk:
  - clusterName: orders
    kafkaVersion: "3.9.x.kraft"
    brokers:
      - b-1.orders.abc123.c2.kafka.us-east-1.amazonaws.com
      - b-2.orders.abc123.c2.kafka.us-east-1.amazonaws.com
    clientAuthentication:
      sasl: {scram: true}
    scramSecrets:
      - username: app
        password: ${K3SP_TEST_SCRAM}
`

// instanceObjects are what kind-aws services install leaves in ns.
func instanceObjects(ns string, ca bool) *fake.Clientset {
	objs := []runtime.Object{&corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: StateConfigMap, Namespace: ns},
		Data: map[string]string{"endpoints": "master.cache.abc123.use1.cache.amazonaws.com elasticache-cache\n" +
			"b-1.orders.abc123.c2.kafka.us-east-1.amazonaws.com msk-orders-b-1\n" +
			"B-2.orders.abc123.c2.kafka.us-east-1.amazonaws.com msk-orders-b-2"},
	}}
	if ca {
		objs = append(objs, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: CASecret, Namespace: ns},
			Data:       map[string][]byte{"ca.crt": []byte("-----BEGIN CERTIFICATE-----\nCA\n")},
		})
	}
	return fake.NewClientset(objs...)
}

func writeConfig(t *testing.T, s string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "kind-aws.yml")
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestEndpointsFromAnInstance(t *testing.T) {
	t.Setenv("K3SP_TEST_TOKEN", "token-0123456789abcdef")
	t.Setenv("K3SP_TEST_SCRAM", "scram-secret")
	c, err := ReadConfig(writeConfig(t, config))
	if err != nil {
		t.Fatal(err)
	}
	in, err := ReadInstance(t.Context(), instanceObjects("chaos-1", true), "chaos-1")
	if err != nil {
		t.Fatal(err)
	}
	eps, err := Endpoints(c, in)
	if err != nil {
		t.Fatal(err)
	}
	ca := "-----BEGIN CERTIFICATE-----\nCA\n"
	want := map[string]string{
		"redis":                 "chaos-1/elasticache-cache:6379",
		"redis.tls":             "true",
		"redis.tls_ca":          ca,
		"redis.tls_server_name": "master.cache.abc123.use1.cache.amazonaws.com",
		"redis.password":        "token-0123456789abcdef",
		"kafka": "b-1.orders.abc123.c2.kafka.us-east-1.amazonaws.com:9096," +
			"b-2.orders.abc123.c2.kafka.us-east-1.amazonaws.com:9096",
		"kafka.broker_map": "b-1.orders.abc123.c2.kafka.us-east-1.amazonaws.com=chaos-1/msk-orders-b-1," +
			"b-2.orders.abc123.c2.kafka.us-east-1.amazonaws.com=chaos-1/msk-orders-b-2",
		"kafka.tls":            "true",
		"kafka.tls_ca":         ca,
		"kafka.username":       "app",
		"kafka.password":       "scram-secret",
		"kafka.sasl_mechanism": "SCRAM-SHA-512",
	}
	for k, v := range want {
		if eps[k] != v {
			t.Errorf("%s = %q, want %q", k, eps[k], v)
		}
	}
	if len(eps) != len(want) {
		t.Errorf("endpoints %v; want exactly %v", eps, want)
	}
}

// Which listener chaos-lab uses follows what kind-aws (and MSK) opens.
func TestMSKListener(t *testing.T) {
	for name, tc := range map[string]struct {
		yaml  string
		port  string
		tls   bool
		creds bool
	}{
		"default TLS":       {"", ":9094", true, false},
		"plaintext":         {"encryptionInfo: {encryptionInTransit: {clientBroker: PLAINTEXT}}", ":9092", false, false},
		"TLS_PLAINTEXT":     {"encryptionInfo: {encryptionInTransit: {clientBroker: TLS_PLAINTEXT}}", ":9094", true, false},
		"auth, no unauth":   {"clientAuthentication: {sasl: {scram: true}}\n    scramSecrets: [{username: u, password: p}]", ":9096", true, true},
		"plaintext + scram": {"encryptionInfo: {encryptionInTransit: {clientBroker: TLS_PLAINTEXT}}\n    clientAuthentication: {unauthenticated: true, sasl: {scram: true}}\n    scramSecrets: [{username: u, password: p}]", ":9096", true, true},
	} {
		t.Run(name, func(t *testing.T) {
			y := "msk:\n  - clusterName: orders\n    brokers: [b-1.orders.abc123.c2.kafka.us-east-1.amazonaws.com, b-2.orders.abc123.c2.kafka.us-east-1.amazonaws.com]\n"
			if tc.yaml != "" {
				y += "    " + tc.yaml + "\n"
			}
			c, err := ReadConfig(writeConfig(t, y))
			if err != nil {
				t.Fatal(err)
			}
			in, err := ReadInstance(t.Context(), instanceObjects("ns", true), "ns")
			if err != nil {
				t.Fatal(err)
			}
			eps, err := Endpoints(c, in)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.HasSuffix(eps["kafka"], tc.port) || (eps["kafka.tls"] == "true") != tc.tls ||
				(eps["kafka.username"] != "") != tc.creds {
				t.Errorf("endpoints %v; want port %s, tls %v, credentials %v", eps, tc.port, tc.tls, tc.creds)
			}
			if _, ok := eps["redis"]; ok {
				t.Error("redis endpoint with no elasticache section")
			}
		})
	}
}

// A stand-in serving TLS with no CA to check it against, or an endpoint name
// the instance does not rewrite, is an error, never a plaintext or unchecked
// client.
func TestEndpointsRefuseWhatTheInstanceLacks(t *testing.T) {
	c, err := ReadConfig(writeConfig(t, config))
	if err != nil {
		t.Fatal(err)
	}
	in, err := ReadInstance(t.Context(), instanceObjects("ns", false), "ns")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = Endpoints(c, in); err == nil || !strings.Contains(err.Error(), CASecret) {
		t.Errorf("no CA: %v; want an error naming %s", err, CASecret)
	}
	in.CA = "x"
	delete(in.Services, "b-2.orders.abc123.c2.kafka.us-east-1.amazonaws.com")
	if _, err = Endpoints(c, in); err == nil || !strings.Contains(err.Error(), "b-2.orders") {
		t.Errorf("missing broker: %v; want an error naming it", err)
	}
	if _, err = ReadInstance(t.Context(), fake.NewClientset(), "ns"); err == nil {
		t.Error("an instance with no state read without error")
	}
	empty, err := ReadConfig(writeConfig(t, "name: x\n"))
	if err != nil {
		t.Fatal(err)
	}
	if eps, err := Endpoints(empty, in); err != nil || len(eps) != 0 {
		t.Errorf("no data services: %v, %v; want none", eps, err)
	}
}
