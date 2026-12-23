package main

import (
	"os"
	"strings"
	"testing"
)

// EXC-1128: the list announces only where main.go hands it out, and only once the publisher is set: the sites and
// preview sweeps start while the handlers are built.
func TestDeploysGetTheAnnouncedCorsListAfterThePublisherIsSet(t *testing.T) {
	body, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	source := string(body)
	for what, wiring := range map[string]string{
		"app deletion":     "appDeploySvc.SetCorsOriginReleaser(origins)\n",
		"its list":         "origins := projectCorsList(sqlStore, provSvc)",
		"sites":            "siteSharedReader(vc), projectCorsList(sqlStore, provSvc))",
		"app previews":     "origins: projectCorsList(sqlStore, provSvc),",
		"suspension catch": "suspensionCatchUp.source = deps.suspensions",
	} {
		if !strings.Contains(source, wiring) {
			t.Errorf("%s: main.go lacks %q", what, wiring)
		}
	}
	set, built := strings.Index(source, "announceProjectChanges(cfg, provSvc)"), strings.Index(source, "deps := buildHandlerDeps(")
	if set < 0 || built < 0 || set > built {
		t.Errorf("the publisher is set at %d, the sweeps start from %d", set, built)
	}
}
