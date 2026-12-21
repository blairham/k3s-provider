// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"testing"

	"github.com/blairham/chaos-lab/pkg/chaos"
)

// A rig's tls knob reaches the descriptor as http_tls, and its brokers as the
// kafka endpoint, at their Services in the run's namespace (#30).
func TestRigTLSAndBrokersReachTheDescriptor(t *testing.T) {
	p, _, _, _ := composeProvider(t, pulled)
	env, err := p.Provision(t.Context(), &chaos.ProvisionRequest{
		RunId: "chaos-r",
		Rig: &chaos.RigSpec{Components: []string{"web", "job"}, Knobs: map[string]string{
			"web.image": "nginx", "web.http_port": "443", "web.tls": "true", "web.kafka_broker": "true",
			"job.image": "busybox", "job.kafka_broker": "true",
		}},
	}, &steps{})
	if err != nil {
		t.Fatal(err)
	}
	if !env.GetComponents()["web"].GetHttpTls() || env.GetComponents()["job"].GetHttpTls() {
		t.Error("http_tls: want web only")
	}
	if got, want := env.GetEndpoints()["kafka"], "chaos-r/job:9092,chaos-r/web:9092"; got != want {
		t.Errorf("kafka endpoint %q, want %q", got, want)
	}
}

// The brokers come from a map: in name order every time, not by chance.
func TestRigBrokersAreInNameOrder(t *testing.T) {
	for i := range 20 {
		p, _, _, _ := composeProvider(t, pulled)
		env, err := p.Provision(t.Context(), &chaos.ProvisionRequest{
			RunId: "chaos-r",
			Rig: &chaos.RigSpec{Components: []string{"web", "job"}, Knobs: map[string]string{
				"web.image": "nginx", "web.kafka_broker": "true", "job.image": "busybox", "job.kafka_broker": "true",
			}},
		}, &steps{})
		if err != nil {
			t.Fatal(err)
		}
		if got := env.GetEndpoints()["kafka"]; got != "chaos-r/job:9092,chaos-r/web:9092" {
			t.Fatalf("run %d: kafka endpoint %q", i, got)
		}
	}
}

// Brokers are joined in name order; a kafka endpoint the run's services hand
// over replaces them, and with no broker there is none.
func TestDescribeKafka(t *testing.T) {
	o := options{components: map[string]*component{}, kafkaBrokers: []string{"kafka", "kafka-1"}}
	if got := describe("k", "/kc", "ns", nil, o).GetEndpoints()["kafka"]; got != "ns/kafka:9092,ns/kafka-1:9092" {
		t.Errorf("rig brokers: %q", got)
	}
	given := map[string]string{"kafka": "b-1.msk:9096"}
	if got := describe("k", "/kc", "ns", given, o).GetEndpoints()["kafka"]; got != "b-1.msk:9096" {
		t.Errorf("services' kafka: %q", got)
	}
	if _, ok := describe("k", "/kc", "ns", nil, options{components: map[string]*component{}}).GetEndpoints()["kafka"]; ok {
		t.Error("a kafka endpoint without brokers")
	}
}
