package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
	"github.com/excalibase/provisioning-poc/internal/service"
)

// EXC-1084: the sweep that moves MySQL backups to the daily schedule starts
// wherever MOCO serves MySQL, and nowhere else.
func TestMySQLBackupScheduleSweepStartsWhereMOCOServesMySQL(t *testing.T) {
	if startMySQLBackupScheduleSweep(service.AlwaysLeader{}, nil, bootInstanceStore(t), nil) {
		t.Error("started without a MOCO provisioner")
	}
	mysql := provisioner.NewMySQLProvisioner(k8s.NewMockClient())
	if !startMySQLBackupScheduleSweep(service.AlwaysLeader{}, mysql, bootInstanceStore(t), nil) {
		t.Error("not started on Kubernetes")
	}
}
