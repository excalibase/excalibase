package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
)

func configCredits(t *testing.T, cfg config.AppConfig, now time.Time, on ...features.Feature) map[string]any {
	t.Helper()
	handler := serveConfigAt(cfg, features.NewStatic(on...), func() time.Time { return now })
	recorder := httptest.NewRecorder()
	handler(recorder, httptest.NewRequest(http.MethodGet, "/api/config", nil))
	var body struct {
		Credits map[string]any `json:"credits"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body.Credits
}

func TestTheConfigAnnouncesTheBillingStartOnlyWhileItIsInTheFutureAndCreditsAreOn(t *testing.T) {
	start := time.Date(2027, 1, 15, 0, 0, 0, 0, time.UTC)
	cfg := config.AppConfig{DeploymentMode: "cloud", Credits: config.CreditsConfig{TermsVersion: "v1", TermsURL: "https://t.test", BillingStartsAt: start}}
	for name, tc := range map[string]struct {
		now  time.Time
		on   []features.Feature
		want string
	}{
		"in the future":   {start.Add(-time.Second), []features.Feature{features.Credits}, "2027-01-15T00:00:00Z"},
		"at the start":    {start, []features.Feature{features.Credits}, ""},
		"after the start": {start.Add(time.Hour), []features.Feature{features.Credits}, ""},
		"credits are off": {start.Add(-time.Hour), nil, ""},
	} {
		credits := configCredits(t, cfg, tc.now, tc.on...)
		got, _ := credits["billingStartsAt"].(string)
		if got != tc.want {
			t.Errorf("%s: billingStartsAt %q, want %q", name, got, tc.want)
		}
		if tc.on != nil && credits["termsUrl"] != "https://t.test" {
			t.Errorf("%s: the terms link is still served: %v", name, credits)
		}
	}
	none := config.AppConfig{DeploymentMode: "cloud", Credits: config.CreditsConfig{TermsVersion: "v1"}}
	if got, present := configCredits(t, none, start, features.Credits)["billingStartsAt"]; present {
		t.Errorf("no date set, no notice: %v", got)
	}
}
