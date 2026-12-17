// SPDX-FileCopyrightText: 2026 Blair Hamilton
// SPDX-License-Identifier: Apache-2.0

// Package services turns a kind-aws services instance into chaos-lab's
// endpoints: the redis and kafka addresses, and the TLS and auth settings
// beside them, so chaos-lab's Redis and Kafka primitives reach the
// ElastiCache and MSK stand-ins exactly as an application in the cluster
// does, at the names AWS gave them.
//
// It is a copy of kind-compose-provider's internal/services, which is internal
// to that module; a fix in one belongs in the other.
//
// What it needs comes from two places. The services config (kind-aws.yml's
// elasticache and msk sections) says how clients connect: ports, transit
// encryption, AUTH token, SASL/SCRAM users. The installed instance says where
// each AWS name lands: its state ConfigMap lists every endpoint name with
// the Service CoreDNS rewrites it to, and its CA Secret holds the CA its
// certificates chain to. Reading the names from the instance, rather than
// re-deriving them, keeps kind-aws the only place its naming rules live.
package services

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/blairham/chaos-lab/pkg/chaos"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/yaml"
)

// kind-aws's names for an instance's objects (internal/addons in kind-aws).
const (
	// StateConfigMap records the instance: "endpoints" is one
	// "<endpoint name> <service>" per line.
	StateConfigMap = "kind-aws-services"
	stateEndpoints = "endpoints"
	// CASecret is the instance's own CA, from a namespaced cert-manager
	// Issuer.
	CASecret = "kind-aws-ca"
)

// MSK's client ports, as kind-aws opens them.
const (
	mskPlaintext = 9092
	mskTLS       = 9094
	mskSCRAM     = 9096
)

// Config is the part of a kind-aws.yml the endpoints depend on. Field names
// are kind-aws's; other sections are ignored.
type Config struct {
	ElastiCache []ElastiCache `json:"elasticache,omitempty"`
	MSK         []MSK         `json:"msk,omitempty"`
	// S3 and PodIdentity are only looked at to say they are not installed:
	// they are parts of a kind-aws cluster, not of its services layer.
	S3          any   `json:"s3,omitempty"`
	PodIdentity []any `json:"podIdentity,omitempty"`
}

// NotInstalled names the sections of c that `kind-aws services install`
// leaves out.
func (c *Config) NotInstalled() []string {
	var out []string
	if c.S3 != nil {
		out = append(out, "s3")
	}
	if len(c.PodIdentity) > 0 {
		out = append(out, "podIdentity")
	}
	return out
}

// ElastiCache is one replication group.
type ElastiCache struct {
	PrimaryEndpoint          string `json:"primaryEndpoint"`
	AuthToken                string `json:"authToken,omitempty"`
	Port                     int32  `json:"port,omitempty"`
	TransitEncryptionEnabled bool   `json:"transitEncryptionEnabled,omitempty"`
}

// MSK is one provisioned cluster.
type MSK struct {
	ClientAuthentication *struct {
		Sasl *struct {
			Scram bool `json:"scram,omitempty"`
		} `json:"sasl,omitempty"`
		Unauthenticated bool `json:"unauthenticated,omitempty"`
	} `json:"clientAuthentication,omitempty"`
	EncryptionInfo struct {
		EncryptionInTransit struct {
			ClientBroker string `json:"clientBroker,omitempty"`
		} `json:"encryptionInTransit"`
	} `json:"encryptionInfo"`
	ClusterName  string   `json:"clusterName"`
	Brokers      []string `json:"brokers"`
	ScramSecrets []struct {
		Username string `json:"username"`
		Password string `json:"password"`
	} `json:"scramSecrets,omitempty"`
}

// ReadConfig reads a services config. Secrets written as ${VAR} are expanded
// from the environment, as kind-aws expands them at install.
func ReadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path) //nolint:gosec // the services config the options name
	if err != nil {
		return nil, fmt.Errorf("services config: %w", err)
	}
	var c Config
	if err := yaml.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("services config %s: %w", path, err)
	}
	for i := range c.ElastiCache {
		e := &c.ElastiCache[i]
		e.AuthToken = os.ExpandEnv(e.AuthToken)
		if e.Port == 0 {
			e.Port = 6379
		}
	}
	for i := range c.MSK {
		m := &c.MSK[i]
		if m.EncryptionInfo.EncryptionInTransit.ClientBroker == "" {
			m.EncryptionInfo.EncryptionInTransit.ClientBroker = "TLS"
		}
		for j := range m.ScramSecrets {
			m.ScramSecrets[j].Password = os.ExpandEnv(m.ScramSecrets[j].Password)
		}
	}
	return &c, nil
}

// Instance is what an installed instance says: the Service each endpoint
// name lands on, and its CA (PEM; empty when nothing serves TLS).
type Instance struct {
	Services  map[string]string
	CA        string
	Namespace string
}

// ReadInstance reads the instance kind-aws installed in ns.
func ReadInstance(ctx context.Context, cs kubernetes.Interface, ns string) (*Instance, error) {
	cm, err := cs.CoreV1().ConfigMaps(ns).Get(ctx, StateConfigMap, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("kind-aws services state in %s: %w", ns, err)
	}
	in := &Instance{Namespace: ns, Services: map[string]string{}}
	for l := range strings.SplitSeq(cm.Data[stateEndpoints], "\n") {
		if name, svc, ok := strings.Cut(strings.TrimSpace(l), " "); ok {
			in.Services[strings.ToLower(name)] = strings.TrimSpace(svc)
		}
	}
	sec, err := cs.CoreV1().Secrets(ns).Get(ctx, CASecret, metav1.GetOptions{})
	switch {
	case apierrors.IsNotFound(err):
	case err != nil:
		return nil, fmt.Errorf("kind-aws services CA in %s: %w", ns, err)
	default:
		in.CA = string(sec.Data["ca.crt"])
		if in.CA == "" {
			in.CA = string(sec.Data["tls.crt"])
		}
	}
	return in, nil
}

func (in *Instance) service(name string) (string, error) {
	svc, ok := in.Services[strings.ToLower(name)]
	if !ok {
		return "", fmt.Errorf("kind-aws services in %s rewrite no %s", in.Namespace, name)
	}
	return svc, nil
}

func (in *Instance) ca(what string) (string, error) {
	if in.CA == "" {
		return "", fmt.Errorf("%s serves TLS, but %s/%s holds no CA", what, in.Namespace, CASecret)
	}
	return in.CA, nil
}

// Endpoints are chaos-lab's endpoints for c's first ElastiCache replication
// group (redis) and first MSK cluster (kafka), as installed in in. A config
// with neither gives none.
func Endpoints(c *Config, in *Instance) (map[string]string, error) {
	eps := map[string]string{}
	if len(c.ElastiCache) > 0 {
		if err := redis(eps, c.ElastiCache[0], in); err != nil {
			return nil, err
		}
	}
	if len(c.MSK) > 0 {
		if err := kafka(eps, c.MSK[0], in); err != nil {
			return nil, err
		}
	}
	return eps, nil
}

// redis is the primary endpoint's Service, port-forwarded by chaos-lab. TLS
// is checked against the primary endpoint name, which the certificate
// carries, as an application's client checks it.
func redis(eps map[string]string, e ElastiCache, in *Instance) error {
	svc, err := in.service(e.PrimaryEndpoint)
	if err != nil {
		return err
	}
	r := chaos.EndpointRedis
	eps[r] = fmt.Sprintf("%s/%s:%d", in.Namespace, svc, e.Port)
	if e.TransitEncryptionEnabled {
		ca, err := in.ca("ElastiCache " + e.PrimaryEndpoint)
		if err != nil {
			return err
		}
		eps[r+".tls"] = "true"
		eps[r+".tls_ca"] = ca
		eps[r+".tls_server_name"] = e.PrimaryEndpoint
	}
	if e.AuthToken != "" {
		eps[r+".password"] = e.AuthToken
	}
	return nil
}

// kafka is the brokers' own AWS names, as a client in AWS bootstraps, plus
// kafka.broker_map naming the Service each one lands on, so chaos-lab reaches
// them through the cluster. The listener is the most guarded one open:
// SASL/SCRAM, else TLS, else plaintext.
func kafka(eps map[string]string, m MSK, in *Instance) error {
	if len(m.Brokers) == 0 {
		return fmt.Errorf("MSK %s: no brokers", m.ClusterName)
	}
	k := chaos.EndpointKafka
	port, scram, tls := mskListener(m)
	if scram && len(m.ScramSecrets) == 0 {
		return fmt.Errorf("MSK %s: SASL/SCRAM with no scramSecrets", m.ClusterName)
	}
	seeds := make([]string, 0, len(m.Brokers))
	routes := make([]string, 0, len(m.Brokers))
	for _, b := range m.Brokers {
		svc, err := in.service(b)
		if err != nil {
			return err
		}
		seeds = append(seeds, b+":"+strconv.Itoa(port))
		routes = append(routes, b+"="+in.Namespace+"/"+svc)
	}
	eps[k] = strings.Join(seeds, ",")
	eps[k+".broker_map"] = strings.Join(routes, ",")
	if tls {
		ca, err := in.ca("MSK " + m.ClusterName)
		if err != nil {
			return err
		}
		eps[k+".tls"] = "true"
		eps[k+".tls_ca"] = ca
	}
	if scram {
		eps[k+".username"] = m.ScramSecrets[0].Username
		eps[k+".password"] = m.ScramSecrets[0].Password
		eps[k+".sasl_mechanism"] = "SCRAM-SHA-512"
	}
	return nil
}

// mskListener is the client listener to use, as kind-aws (and MSK) opens
// them from clientBroker and clientAuthentication.
func mskListener(m MSK) (port int, scram, tls bool) {
	a := m.ClientAuthentication
	unauthenticated := a == nil || a.Unauthenticated
	broker := m.EncryptionInfo.EncryptionInTransit.ClientBroker
	switch {
	case a != nil && a.Sasl != nil && a.Sasl.Scram:
		return mskSCRAM, true, true
	case broker != "PLAINTEXT" && unauthenticated:
		return mskTLS, false, true
	default:
		return mskPlaintext, false, false
	}
}
