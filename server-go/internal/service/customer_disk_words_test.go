package service

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1244: a full MySQL disk does not stop the database, and the warning says what to do.
func TestCustomerDisk_AMySQLWarningSaysWhatAFullDiskDoesAndWhatToDo(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	lab.inst.DBType = domain.MySQL
	if err := lab.instances.Update(lab.inst); err != nil {
		t.Fatal(err)
	}
	lab.pass(81)

	want := "Your MySQL database disk is over 80% full (data and change logs). When it is full, writes fail; reading still works. " +
		"To avoid this, delete data you do not need, or move to a bigger plan. Need help? Contact support"
	alerts := lab.alerts.GetActiveAlertsForProject("p1")
	if len(alerts) != 1 || alerts[0].Message != want {
		t.Fatalf("alerts = %+v", alerts)
	}
	if len(lab.sender.sent) != 1 {
		t.Fatalf("mails = %d", len(lab.sender.sent))
	}
	body := lab.sender.sent[0].TextBody
	if !strings.Contains(body, want+".\n") || strings.Contains(body, "it stops") || strings.Contains(body, "What to do") {
		t.Errorf("mail = %q", body)
	}
}
