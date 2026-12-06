package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/service"
)

func TestTheReplicaBuilderIsWiredOnKubernetesOnly(t *testing.T) {
	cases := map[string]struct {
		mode string
		kube k8s.KubeClient
		want bool
	}{
		"kubernetes":  {"", k8s.NewMockClient(), true},
		"single host": {"docker", k8s.NewMockClient(), false},
		"no cluster":  {"", nil, false},
	}
	for name, c := range cases {
		svc := service.NewProvisioningService(nil, nil, c.kube)
		wireReplicaBuilder(config.AppConfig{ProvisionerMode: c.mode}, svc, c.kube)
		if svc.ReplicaBuilderWired() != c.want {
			t.Errorf("%s: wired = %v, want %v", name, !c.want, c.want)
		}
	}
}
