package apphost_test

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
)

func TestValidateAcceptsTheKnownEgressProfiles(t *testing.T) {
	for _, profile := range []string{apphost.EgressDefault, apphost.EgressCloudflareTunnel} {
		app := validApp()
		app.Egress = profile
		if err := app.Validate(); err != nil {
			t.Errorf("egress %q: %v", profile, err)
		}
	}
}

// An unknown profile is refused, never read as the open default.
func TestValidateRefusesAnUnknownEgressProfile(t *testing.T) {
	app := validApp()
	app.Egress = "world"
	err := app.Validate()
	if err == nil || !strings.Contains(err.Error(), "egress") {
		t.Fatalf("want an egress refusal, got %v", err)
	}
}
