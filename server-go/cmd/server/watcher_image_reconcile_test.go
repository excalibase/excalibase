package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

const (
	wiredRowImage = "docker.io/excalibase/excalibase-watcher-go:main-a@sha256:111"
	wiredDocImage = "docker.io/excalibase/excalibase-watcher-go:main-b@sha256:222"
)

func TestWatcherImageReconcileReadsPodsOnKubernetes(t *testing.T) {
	cfg := config.AppConfig{WatcherImage: wiredRowImage, DocumentDBWatcherImage: wiredDocImage, WatcherChartPath: "/charts/excalibase-watcher"}
	got, ok := watcherImageReconcileConfig(cfg, k8s.NewMockClient(), nil)
	if !ok || got.Kube == nil || got.Docker != nil {
		t.Fatalf("ok %v, kube %v, docker %v", ok, got.Kube, got.Docker)
	}
	if got.Want.Row != wiredRowImage || got.Want.Document != wiredDocImage {
		t.Errorf("want %+v", got.Want)
	}
}

func TestWatcherImageReconcileReadsContainersOnASingleHost(t *testing.T) {
	cfg := config.AppConfig{ProvisionerMode: singleHostMode, WatcherImage: wiredRowImage}
	got, ok := watcherImageReconcileConfig(cfg, nil, noDocker{})
	if !ok || got.Docker == nil || got.Kube != nil {
		t.Fatalf("ok %v, kube %v, docker %v", ok, got.Kube, got.Docker)
	}
}

func TestWatcherImageReconcileDoesNotRunWithoutAnImageOrAPlace(t *testing.T) {
	cases := map[string]struct {
		cfg    config.AppConfig
		kube   k8s.KubeClient
		docker provisioner.DockerClient
	}{
		"no image":          {config.AppConfig{WatcherChartPath: "/c"}, k8s.NewMockClient(), nil},
		"no chart":          {config.AppConfig{WatcherImage: wiredRowImage}, k8s.NewMockClient(), nil},
		"no cluster":        {config.AppConfig{WatcherImage: wiredRowImage, WatcherChartPath: "/c"}, nil, nil},
		"single host, none": {config.AppConfig{ProvisionerMode: singleHostMode, WatcherImage: wiredRowImage}, nil, nil},
	}
	for name, c := range cases {
		if _, ok := watcherImageReconcileConfig(c.cfg, c.kube, c.docker); ok {
			t.Errorf("%s: the reconcile would run", name)
		}
	}
}

type noDocker struct{ provisioner.DockerClient }
