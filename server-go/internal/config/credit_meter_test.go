package config

import (
	"strings"
	"testing"
)

var meterEnvs = []string{
	"CREDIT_PRICES",
	"CREDIT_GRACE_DAYS",
	"CREDIT_TRANSITION_MAX_AGE_MINUTES",
	"CREDIT_SURGE_PRICE_PERCENT",
}

func clearMeterEnv(t *testing.T) {
	t.Helper()
	t.Setenv("CORS_ORIGINS", "https://app.test")
	for _, env := range meterEnvs {
		t.Setenv(env, "")
	}
}

func TestMeterDefaultsAreThePlansPrices(t *testing.T) {
	clearMeterEnv(t)
	got := Load().CreditMeter
	got.err = nil
	want := CreditMeterConfig{
		PriceVersion: "v2",
		Container:    CreditRates{VCPUMonthMicros: 7_300_000, RAMGiBMonthMicros: 2_900_000, DiskGiBMonthMicros: 50_000},
		Database:     CreditRates{VCPUMonthMicros: 12_200_000, RAMGiBMonthMicros: 4_900_000, DiskGiBMonthMicros: 80_000},
		GraceDays:    7, TransitionMaxAgeMinutes: 30, SurgePricePercent: 100,
	}
	if got != want {
		t.Errorf("defaults:\n got %+v\nwant %+v", got, want)
	}
	if err := Load().Validate(); err != nil {
		t.Errorf("defaults do not validate: %v", err)
	}
}

func TestMeterPricesCanBeChanged(t *testing.T) {
	clearMeterEnv(t)
	t.Setenv("CREDIT_PRICES", `{"version":"v9","container":{"vcpuMonthMicros":1,"ramGiBMonthMicros":2,"diskGiBMonthMicros":3},"database":{"vcpuMonthMicros":4,"ramGiBMonthMicros":5,"diskGiBMonthMicros":6}}`)
	got := Load().CreditMeter
	if got.PriceVersion != "v9" || got.Container != (CreditRates{1, 2, 3}) || got.Database != (CreditRates{4, 5, 6}) {
		t.Fatalf("prices %+v", got)
	}
	if err := Load().Validate(); err != nil {
		t.Fatal(err)
	}
}

const (
	okRates      = `{"vcpuMonthMicros":1,"ramGiBMonthMicros":1,"diskGiBMonthMicros":1}`
	legacyPrices = `{"version":"v1","vcpuMonthMicros":12000000,"ramGiBMonthMicros":6000000,"diskGiBMonthMicros":120000}`
)

func TestABadPriceStopsTheBoot(t *testing.T) {
	for name, raw := range map[string]string{
		"not json":                 "12",
		"no version":               `{"container":` + okRates + `,"database":` + okRates + `}`,
		"no container":             `{"version":"v","database":` + okRates + `}`,
		"no database":              `{"version":"v","container":` + okRates + `}`,
		"missing price":            `{"version":"v","container":{"vcpuMonthMicros":1},"database":` + okRates + `}`,
		"negative price":           `{"version":"v","container":` + okRates + `,"database":{"vcpuMonthMicros":-1,"ramGiBMonthMicros":1,"diskGiBMonthMicros":1}}`,
		"negative container price": `{"version":"v","container":{"vcpuMonthMicros":1,"ramGiBMonthMicros":-1,"diskGiBMonthMicros":1},"database":` + okRates + `}`,
	} {
		clearMeterEnv(t)
		t.Setenv("CREDIT_PRICES", raw)
		if Load().Validate() == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestTheOldSingleRateShapeIsRefusedWithAClearMessage(t *testing.T) {
	clearMeterEnv(t)
	t.Setenv("CREDIT_PRICES", legacyPrices)
	err := Load().Validate()
	if err == nil || !strings.Contains(err.Error(), "old single-rate shape") || !strings.Contains(err.Error(), `"container"`) {
		t.Fatalf("the v1 shape must stop the boot and say how to write v2, got %v", err)
	}
}

func TestZeroPricesAreAllowed(t *testing.T) {
	clearMeterEnv(t)
	t.Setenv("CREDIT_PRICES", `{"version":"free","container":{"vcpuMonthMicros":0,"ramGiBMonthMicros":0,"diskGiBMonthMicros":0},"database":`+okRates+`}`)
	if err := Load().Validate(); err != nil {
		t.Fatalf("a price of 0 is valid: %v", err)
	}
}

func TestTheGracePeriodIsSevenDaysAndCanBeChanged(t *testing.T) {
	clearMeterEnv(t)
	if got := Load().CreditMeter.GraceDays; got != 7 {
		t.Fatalf("default %d", got)
	}
	t.Setenv("CREDIT_GRACE_DAYS", "0")
	if got := Load().CreditMeter.GraceDays; got != 0 || Load().Validate() != nil {
		t.Fatalf("zero days means pausing at once: %d", got)
	}
	t.Setenv("CREDIT_GRACE_DAYS", "14")
	if got := Load().CreditMeter.GraceDays; got != 14 {
		t.Fatalf("set %d", got)
	}
}

func TestABadGracePeriodStopsTheBoot(t *testing.T) {
	for _, bad := range []string{"-1", "seven", "1.5", "4000"} {
		clearMeterEnv(t)
		t.Setenv("CREDIT_GRACE_DAYS", bad)
		if Load().Validate() == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestAChangingStateStopsHoldingAnOrgAfterHalfAnHourUnlessConfigured(t *testing.T) {
	clearMeterEnv(t)
	if got := Load().CreditMeter.TransitionMaxAgeMinutes; got != 30 {
		t.Fatalf("default %d", got)
	}
	t.Setenv("CREDIT_TRANSITION_MAX_AGE_MINUTES", "90")
	if got := Load().CreditMeter.TransitionMaxAgeMinutes; got != 90 || Load().Validate() != nil {
		t.Fatalf("set %d", got)
	}
	for _, bad := range []string{"0", "-5", "soon", "1.5", "5000"} {
		t.Setenv("CREDIT_TRANSITION_MAX_AGE_MINUTES", bad)
		if Load().Validate() == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

// EXC-918: the warm second set of a blue-green switch is priced as a percent of what the app's CPU and RAM cost.
func TestSurgePricePercentIsConfigurableAndABadOneStopsTheBoot(t *testing.T) {
	clearMeterEnv(t)
	t.Setenv("CREDIT_SURGE_PRICE_PERCENT", "50")
	if got := Load().CreditMeter.SurgePricePercent; got != 50 {
		t.Fatalf("percent = %d, want 50", got)
	}
	t.Setenv("CREDIT_SURGE_PRICE_PERCENT", "0")
	if got := Load().CreditMeter.SurgePricePercent; got != 0 {
		t.Fatalf("a free surge must be possible, got %d", got)
	}
	for _, bad := range []string{"-1", "1001", "half", "1.5"} {
		t.Setenv("CREDIT_SURGE_PRICE_PERCENT", bad)
		if err := Load().Validate(); err == nil {
			t.Errorf("CREDIT_SURGE_PRICE_PERCENT=%q was accepted", bad)
		}
	}
}

func TestSurgePricePercentDefaultsToTheFullAppPrice(t *testing.T) {
	clearMeterEnv(t)
	if got := Load().CreditMeter.SurgePricePercent; got != 100 {
		t.Fatalf("unset percent = %d, want 100", got)
	}
}
