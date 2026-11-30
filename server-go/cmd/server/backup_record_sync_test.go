package main

import (
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
)

func TestBackupRecordSyncStartsOnlyWhereKubernetesHoldsTheBackups(t *testing.T) {
	store := bootInstanceStore(t)
	k8sOnly := service.NewBackupServiceWithAdapters(store, map[domain.DeploymentMode]service.BackupAdapter{domain.ModeK8s: &service.K8sBackupAdapter{}}, "")
	dockerOnly := service.NewBackupServiceWithAdapters(store, map[domain.DeploymentMode]service.BackupAdapter{}, "")
	cases := []struct {
		name     string
		cfg      config.AppConfig
		backups  *service.BackupService
		wantRuns bool
	}{
		{"kubernetes with its adapter", config.AppConfig{ProvisionerMode: "k8s", BackupRecordSyncInterval: time.Hour}, k8sOnly, true},
		{"single host", config.AppConfig{ProvisionerMode: "docker", BackupRecordSyncInterval: time.Hour}, k8sOnly, false},
		{"no kubernetes adapter", config.AppConfig{ProvisionerMode: "k8s", BackupRecordSyncInterval: time.Hour}, dockerOnly, false},
		{"switched off by a zero interval", config.AppConfig{ProvisionerMode: "k8s"}, k8sOnly, false},
	}
	for _, tc := range cases {
		if got := startBackupRecordSync(tc.cfg, noLeader{}, nil, store, tc.backups); got != tc.wantRuns {
			t.Errorf("%s: started = %v, want %v", tc.name, got, tc.wantRuns)
		}
	}
}
