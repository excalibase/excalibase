package config

import (
	"strings"
	"testing"
	"time"
)

var creditEnvs = []string{"CREDITS_TRIAL_DOLLARS", "CREDITS_TRIAL_DAYS", "CREDITS_TRIAL_CAP", "CREDITS_ADMIN_GRANT_CAP_DOLLARS", "CREDITS_TERMS_VERSION", "CREDITS_TERMS_URL", "CREDITS_BILLING_STARTS_AT"}

func clearCreditEnv(t *testing.T) {
	t.Helper()
	t.Setenv("CORS_ORIGINS", "https://app.test")
	for _, env := range creditEnvs {
		t.Setenv(env, "")
	}
}

func TestCreditDefaultsAreTheDecidedValues(t *testing.T) {
	clearCreditEnv(t)
	got := Load().Credits
	got.err = nil
	want := CreditsConfig{TrialDollars: 300, TrialDays: 90, TrialCap: 40, AdminGrantCapDollars: 1000, TermsVersion: "v1", TermsURL: "https://excalibase.io/credit-terms"}
	if got != want {
		t.Errorf("defaults:\n got %+v\nwant %+v", got, want)
	}
	if err := Load().Validate(); err != nil {
		t.Errorf("defaults do not validate: %v", err)
	}
}

func TestCreditValuesCanBeChangedAndABadOneStopsTheBoot(t *testing.T) {
	clearCreditEnv(t)
	t.Setenv("CREDITS_TRIAL_DOLLARS", "100")
	t.Setenv("CREDITS_TRIAL_CAP", "5")
	if got := Load().Credits; got.TrialDollars != 100 || got.TrialCap != 5 {
		t.Fatalf("%+v", got)
	}
	for _, bad := range []string{"abc", "0", "-3", "1.5"} {
		t.Setenv("CREDITS_TRIAL_DAYS", bad)
		if Load().Validate() == nil {
			t.Errorf("CREDITS_TRIAL_DAYS=%q was accepted", bad)
		}
	}
}

func TestBillingStartDateIsEmptyByDefaultAndParsedFromRFC3339(t *testing.T) {
	clearCreditEnv(t)
	if got := Load().Credits.BillingStartsAt; !got.IsZero() {
		t.Fatalf("no date by default, got %v", got)
	}
	t.Setenv("CREDITS_BILLING_STARTS_AT", "2027-01-15T00:00:00+07:00")
	cfg := Load()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("a valid RFC3339 date was refused: %v", err)
	}
	want := time.Date(2027, 1, 14, 17, 0, 0, 0, time.UTC)
	if got := cfg.Credits.BillingStartsAt; !got.Equal(want) || got.Location() != time.UTC {
		t.Fatalf("got %v want %v in UTC", got, want)
	}
}

func TestABadBillingStartDateStopsTheBootNamingTheKey(t *testing.T) {
	clearCreditEnv(t)
	for _, bad := range []string{"2027-01-15", "next month", "15/01/2027", "2027-13-01T00:00:00Z"} {
		t.Setenv("CREDITS_BILLING_STARTS_AT", bad)
		err := Load().Validate()
		if err == nil || !strings.Contains(err.Error(), "CREDITS_BILLING_STARTS_AT") {
			t.Errorf("%q: want an error naming CREDITS_BILLING_STARTS_AT, got %v", bad, err)
		}
	}
}
