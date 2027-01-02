package storage

import (
	"strings"
	"testing"
)

func TestADeleteRefusalSentenceForTheCustomer(t *testing.T) {
	apps := &DatabaseHoldsAppsError{ProjectID: "proj-b", HeldBy: "proj-a"}
	if got := apps.CustomerSentence(); got != ErrDatabaseHoldsApps.Error() || strings.Contains(got, "proj-") {
		t.Fatalf("apps = %q", got)
	}
	// This one says which database stands in the way, so it keeps both ids.
	held := &AppsNamespaceHeldError{ProjectID: "proj-a", HeldBy: "proj-b"}
	if got := held.CustomerSentence(); got != held.Error() || !strings.Contains(got, "proj-b") {
		t.Fatalf("held = %q", got)
	}
}
