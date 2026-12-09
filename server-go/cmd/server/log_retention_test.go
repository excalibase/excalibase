package main

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"
)

// EXC-659: the sweep starts where Kubernetes runs the projects and nowhere else.
func TestLogPlanSweepStartsOnlyOnKubernetes(t *testing.T) {
	store, _ := storage.NewFileSystemStore(t.TempDir())
	kube := k8s.NewClientFromInterfaces(fake.NewSimpleClientset(), dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	on := config.AppConfig{LogRetention: config.LogRetention{Configured: true}}
	notSet := config.AppConfig{}
	lock := noLeader{}
	for name, tc := range map[string]struct {
		cfg  config.AppConfig
		kube k8s.KubeClient
		want int
	}{
		"no Kubernetes": {on, nil, 0},
		"not set up":    {notSet, kube, 0},
		"single host":   {config.AppConfig{ProvisionerMode: "docker", LogRetention: on.LogRetention}, kube, 0},
		"kubernetes":    {on, kube, 1},
	} {
		svc := service.NewProvisioningService(store, provisioner.NewFactory(), tc.kube)
		if got := startLogPlanSweep(ctx, tc.cfg, svc, tc.kube, lock); got != tc.want {
			t.Errorf("%s: started %d sweeps, want %d", name, got, tc.want)
		}
	}
}
