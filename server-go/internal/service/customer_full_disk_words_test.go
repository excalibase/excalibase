package service

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// The 80% and 90% mails say what will happen at a full disk, what to do, and that it is the owner's to do.
func TestDiskWarningMail_SaysWhatHappensAndWhatToDo(t *testing.T) {
	const held, stops = "can stop, and may stay stopped: contact us", "the database stops and your app cannot use it"
	const free, larger = "write to support for a larger disk", "make the disk larger, up to the largest your plan allows"
	for name, tc := range map[string]struct {
		change           func(*domain.DatabaseInstance)
		says, way, never string
	}{
		"free":             {func(i *domain.DatabaseInstance) { i.Tier = domain.Free }, held, free, stops},
		"paid":             {func(i *domain.DatabaseInstance) { i.Tier = domain.Standard }, stops, larger, "read-only"},
		"free single host": {func(i *domain.DatabaseInstance) { i.Tier, i.DeploymentMode = domain.Free, domain.ModeDocker }, stops, "This needs you", "larger disk"},
		"free documents":   {func(i *domain.DatabaseInstance) { i.Tier, i.DocumentDB = domain.Free, true }, "drop a collection", free, "DELETE"},
	} {
		t.Run(name, func(t *testing.T) {
			for _, percent := range []float64{81, 91} {
				checkWarningMail(t, percent, tc.change, []string{tc.says, tc.way, "This needs you", "Before a big import"}, tc.never)
			}
		})
	}
}

func checkWarningMail(t *testing.T, percent float64, change func(*domain.DatabaseInstance), says []string, never string) {
	t.Helper()
	lab := newDiskLab(t, "owner@example.test")
	change(lab.inst)
	if err := lab.instances.Update(lab.inst); err != nil {
		t.Fatal(err)
	}
	lab.pass(percent)
	body := lab.sender.sent[0].TextBody
	for _, want := range says {
		if !strings.Contains(body, want) {
			t.Errorf("%v%%: does not say %q:\n%s", percent, want, body)
		}
	}
	if strings.Contains(body, "..") {
		t.Errorf("%v%%: two full stops:\n%s", percent, body)
	}
	if strings.Contains(body, never) {
		t.Errorf("%v%%: says %q:\n%s", percent, never, body)
	}
}

func TestReadOnlyMail_SaysItNeedsTheOwner(t *testing.T) {
	for _, documentDB := range []bool{false, true} {
		lab := newDiskLab(t, "owner@example.test")
		lab.inst.Tier, lab.inst.DocumentDB = domain.Free, documentDB
		if err := lab.instances.Update(lab.inst); err != nil {
			t.Fatal(err)
		}
		lab.readOnly(true, false)
		body := lab.sender.sent[0].TextBody
		if strings.Contains(body, "..") {
			t.Errorf("documents=%v: two full stops:\n%s", documentDB, body)
		}
		for _, want := range []string{"This needs you", "can stop and stay stopped: contact us"} {
			if !strings.Contains(body, want) {
				t.Errorf("documents=%v: does not say %q:\n%s", documentDB, want, body)
			}
		}
	}
}

// Deleting rows alone gives a Postgres disk nothing back.
func TestDiskWarningMail_SaysHowRoomIsReallyMade(t *testing.T) {
	lab := newDiskLab(t, "owner@example.test")
	lab.pass(81)
	for _, want := range []string{"drop or truncate a table", "VACUUM FULL", "deleting alone frees no disk"} {
		if body := lab.sender.sent[0].TextBody; !strings.Contains(body, want) {
			t.Errorf("does not say %q:\n%s", want, body)
		}
	}
}
