package main

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-588: MySQL client work feeds the idle sweep, where MySQL is served.
func TestMySQLIdleActivityNeedsMySQLServed(t *testing.T) {
	mysql := provisioner.NewMySQLProvisioner(k8s.NewMockClient())
	if mysqlIdleActivity(mysql) == nil {
		t.Error("no MySQL activity reader")
	}
	if mysqlIdleActivity(nil) != nil {
		t.Error("a MySQL activity reader where MySQL is not served")
	}
}
