package creditnotice

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/creditzero"
)

// An org whose apps were never deployed runs nothing above its allowance: the mail names the apps
// that hold the reservation and announces no pause of the database.
func TestUndeployedAppsAreNamedAndTheRunningDatabaseIsNot(t *testing.T) {
	w, box := newWorld(), &outbox{}
	w.holdings = creditzero.Holdings{
		CPUMilli: 1250, MemoryBytes: 1280 * mib,
		Pausable:    []creditzero.Service{{Kind: creditzero.KindDatabase, ServiceID: "p1", Name: "shopdb", CPUMilli: 500, MemoryBytes: 512 * mib}},
		NotDeployed: []creditzero.Service{{Kind: creditzero.KindApp, ServiceID: "a1", Name: "storefront", CPUMilli: 750, MemoryBytes: 768 * mib}},
	}
	pass(t, newNotifier(w, box))
	if len(box.sent) == 0 {
		t.Fatal("the org was told nothing")
	}
	msg := box.sent[0]
	text := msg.Subject + msg.TextBody
	if strings.Contains(text, "shopdb") || strings.Contains(msg.Subject, "will pause") {
		t.Errorf("the mail announces a pause of the database:\n%s\n%s", msg.Subject, msg.TextBody)
	}
	for _, want := range []string{"storefront", "never deployed", "Nothing you are running will be paused", "help@excalibase.test"} {
		if !strings.Contains(text, want) {
			t.Errorf("the mail must say %q:\n%s", want, msg.TextBody)
		}
	}
}

// Running compute above the allowance is still named, with the undeployed apps beside it.
func TestWhatRunsAboveTheAllowanceAndTheUndeployedAppsAreBothNamed(t *testing.T) {
	w, box := newWorld(), &outbox{}
	w.holdings = creditzero.Holdings{
		CPUMilli: 2000, MemoryBytes: 1024 * mib,
		Pausable: []creditzero.Service{
			{Kind: creditzero.KindDatabase, ServiceID: "p1", Name: "shopdb", CPUMilli: 500},
			{Kind: creditzero.KindApp, ServiceID: "a2", Name: "worker", CPUMilli: 750, CreatedAt: epoch},
		},
		NotDeployed: []creditzero.Service{{Kind: creditzero.KindApp, ServiceID: "a1", Name: "storefront", CPUMilli: 750}},
	}
	pass(t, newNotifier(w, box))
	if len(box.sent) == 0 {
		t.Fatal("the org was told nothing")
	}
	text := box.sent[0].TextBody
	if !strings.Contains(text, "worker") || !strings.Contains(text, "storefront") || strings.Contains(text, "shopdb") {
		t.Errorf("what runs above the allowance is the worker; the storefront was never deployed:\n%s", text)
	}
}
