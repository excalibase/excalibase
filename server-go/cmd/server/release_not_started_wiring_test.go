package main

import (
	"os"
	"strings"
	"testing"
)

// The guard asks what a release owes, and a release that gives an app up tells its owners.
func TestTheGuardAndTheReleaseKnowOfEachOther(t *testing.T) {
	for file, want := range map[string]string{
		"crash_guard.go":   "postgres.NewAdminConsole(deps.sqlStore.DB()).OwesStart,",
		"admin_console.go": "suspensions.SetNotStarted(notStartedNotice(cfg, sqlStore, mail))",
	} {
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(body), want) {
			t.Errorf("%s never says %s", file, want)
		}
	}
}
