// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package kube

import (
	"context"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestDecode(t *testing.T) {
	objs, err := Decode([]byte("---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\n---\n\n---\n" +
		`{"apiVersion": "v1", "kind": "Service", "metadata": {"name": "b"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(objs) != 2 || objs[0].GetKind() != "ConfigMap" || objs[1].GetName() != "b" {
		t.Fatalf("decoded %v", objs)
	}
	if _, err := Decode([]byte("metadata: {name: a}\n")); err == nil || !strings.Contains(err.Error(), "kind") {
		t.Errorf("a document without a kind: %v", err)
	}
}

func deployment(name string, want, available int32) *appsv1.Deployment {
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns", Generation: 1},
		Spec:       appsv1.DeploymentSpec{Replicas: &want},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration: 1, Replicas: want, UpdatedReplicas: want, AvailableReplicas: available,
		},
	}
}

func TestNotReadyNamesTheWorkloadsStillRollingOut(t *testing.T) {
	c := &Client{CS: fake.NewClientset(deployment("ready", 2, 2), deployment("slow", 2, 1))}
	got, err := c.notReady(context.Background(), "ns")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != "Deployment/slow" {
		t.Fatalf("not ready = %v, want only Deployment/slow", got)
	}
	err = c.WaitWorkloads(context.Background(), "ns", 10*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "Deployment/slow") {
		t.Errorf("WaitWorkloads: %v, want it to name Deployment/slow", err)
	}
	ready := &Client{CS: fake.NewClientset(deployment("ready", 2, 2))}
	if err := ready.WaitWorkloads(context.Background(), "ns", time.Second); err != nil {
		t.Errorf("all ready: %v", err)
	}
}

// An answer with no result is a Prometheus that has not scraped yet.
func TestHasSamples(t *testing.T) {
	if err := hasSamples([]byte(`{"data":{"result":[{"metric":{},"value":[1,"2"]}]}}`)); err != nil {
		t.Errorf("one sample: %v", err)
	}
	for _, body := range []string{`{"data":{"result":[]}}`, `not json`} {
		if hasSamples([]byte(body)) == nil {
			t.Errorf("%s: want an error", body)
		}
	}
}
