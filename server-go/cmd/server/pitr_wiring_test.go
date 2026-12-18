package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// A point-in-time restore picks its backup by the archive's timelines, which
// only a wired archive reader can read.
func TestTheServerReadsTheArchiveWhenItRestores(t *testing.T) {
	backups, _ := buildBackupService(config.AppConfig{}, nil, nil, k8s.NewMockClient(), nil, nil, nil)

	if adapter := backups.K8sPostgres(); adapter == nil || !adapter.ReadsArchiveTimelines() {
		t.Fatal("the k8s restore adapter has no archive reader")
	}
}
