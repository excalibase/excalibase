package service

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1244: a full MySQL disk does not stop the database, and the warning says what to do.
func TestCustomerDisk_AMySQLWarningSaysWhatAFullDiskDoesAndWhatToDo(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	lab.inst.DBType, lab.inst.Tier = domain.MySQL, domain.Free
	if err := lab.instances.Update(lab.inst); err != nil {
		t.Fatal(err)
	}
	lab.pass(81)

	want := "Your MySQL database disk is over 80% full (data and change logs). When it is full, writes fail; reading still works. " +
		"Rows removed with DELETE give no disk space back: MySQL keeps their room inside the table. " +
		"A very large DELETE first needs more disk. To free space, drop tables you do not need, or empty them " +
		"with TRUNCATE TABLE. Dropping and emptying are both refused for a table that other tables refer to. OPTIMIZE TABLE rebuilds " +
		"a table smaller after deleting rows from it. It needs room for a second copy of that table. " +
		"You can also write to support for a larger disk. Need help? Contact support"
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

func TestCustomerDisk_APaidMySQLWarningNamesGrowingTheDisk(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	lab.inst.DBType, lab.inst.Tier = domain.MySQL, domain.Standard
	lab.pass(91)
	const way = "You can also make the disk larger in Project settings, up to the largest your plan allows. Need help?"
	for _, alert := range lab.alerts.GetActiveAlertsForProject("p1") {
		if !strings.Contains(alert.Message, way) {
			t.Errorf("%s: %q", alert.Metric, alert.Message)
		}
	}
	if len(lab.alerts.GetActiveAlertsForProject("p1")) == 0 {
		t.Fatal("no alert")
	}
}

// EXC-1244: a single host has no disk per database to grow, and the server refuses the change there.
func TestCustomerDisk_ASingleHostMySQLIsNotToldToGrowItsDisk(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	lab.inst.DBType, lab.inst.Tier, lab.inst.DeploymentMode = domain.MySQL, domain.Standard, domain.ModeDocker
	if err := lab.instances.Update(lab.inst); err != nil {
		t.Fatal(err)
	}
	lab.pass(91)
	lab.readOnly(true, false)
	alerts := lab.alerts.GetActiveAlertsForProject("p1")
	if len(alerts) == 0 || len(lab.sender.sent) == 0 {
		t.Fatalf("alerts %d, mails %d", len(alerts), len(lab.sender.sent))
	}
	for _, alert := range alerts {
		if strings.Contains(alert.Message, "disk larger") {
			t.Errorf("%s: %q", alert.Metric, alert.Message)
		}
	}
	for _, mail := range lab.sender.sent {
		if strings.Contains(mail.TextBody, "disk larger") {
			t.Errorf("%s:\n%s", mail.Subject, mail.TextBody)
		}
	}
}

// EXC-1244: each mail advises only what its database can do.
func TestCustomerDisk_MailsAdviseOnlyWhatTheDatabaseCanDo(t *testing.T) {
	level := 90.0
	ownData := domain.Alert{Metric: diskCriticalMetric, Threshold: &level, Message: dataDiskPrefix + " 90% of its plan's disk"}
	connections := domain.Alert{Metric: connectionsMetric}
	cases := map[string]struct {
		inst        domain.DatabaseInstance
		alert       domain.Alert
		says, never string
	}{
		"paid disk, only up to the plan's largest":     {domain.DatabaseInstance{Tier: domain.Standard}, ownData, "up to the largest your plan allows", "bigger disk"},
		"single host Postgres own data":                {domain.DatabaseInstance{Tier: domain.Standard, DeploymentMode: domain.ModeDocker}, ownData, "Drop or empty", "disk larger"},
		"single host DocumentDB":                       {domain.DatabaseInstance{Tier: domain.Enterprise, DeploymentMode: domain.ModeDocker, DocumentDB: true}, ownData, "Drop a collection", "plan"},
		"MySQL connections are the same on every plan": {domain.DatabaseInstance{DBType: domain.MySQL, Tier: domain.Free}, connections, "connection pool", "plan"},
		"Postgres connections":                         {domain.DatabaseInstance{Tier: domain.Free}, connections, ", or write to support if you need more connections.", "disk"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := noticeText(tc.alert, &tc.inst).advice
			if !strings.Contains(got, tc.says) || strings.Contains(got, tc.never) {
				t.Errorf("want %q and never %q:\n%s", tc.says, tc.never, got)
			}
		})
	}
}

func TestCustomerDisk_MySQLAlertNamesOnlyTheWaysOutItHas(t *testing.T) {
	cases := map[string]struct {
		inst        domain.DatabaseInstance
		says, never string
	}{
		"paid":        {domain.DatabaseInstance{DBType: domain.MySQL, Tier: domain.Standard}, "up to the largest your plan allows", "%"},
		"Free":        {domain.DatabaseInstance{DBType: domain.MySQL, Tier: domain.Free}, "You can also write to support for a larger disk.", "disk larger"},
		"single host": {domain.DatabaseInstance{DBType: domain.MySQL, Tier: domain.Standard, DeploymentMode: domain.ModeDocker}, "Need help?", "larger disk"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := diskMessage(&tc.inst, 90)
			if !strings.Contains(got, tc.says) || strings.Contains(strings.Replace(got, "90% full", "", 1), tc.never) {
				t.Errorf("want %q and never %q:\n%s", tc.says, tc.never, got)
			}
		})
	}
}

// The warning of a disk measured as a whole names the way out this database has (EXC-1640).
func TestTheWholeDiskWarningNamesAWayOutThatExists(t *testing.T) {
	level := 90.0
	alert := domain.Alert{Metric: diskCriticalMetric, Threshold: &level, Message: "Your database disk is over 90% full"}
	for name, tc := range map[string]struct {
		inst        domain.DatabaseInstance
		want, never string
	}{
		"Free":        {domain.DatabaseInstance{Tier: domain.Free}, ", or write to support for a larger disk.", "make the disk larger"},
		"paid":        {domain.DatabaseInstance{Tier: domain.Standard}, ", or make the disk larger, up to the largest your plan allows.", "write to support"},
		"single host": {domain.DatabaseInstance{Tier: domain.Standard, DeploymentMode: domain.ModeDocker}, "(deleting alone frees no disk). This needs you", "larger"},
	} {
		advice := noticeText(alert, &tc.inst).advice
		if !strings.Contains(advice, tc.want) || strings.Contains(advice, tc.never) {
			t.Errorf("%s: %s", name, advice)
		}
	}
}
