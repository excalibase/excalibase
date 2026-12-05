package config

import "testing"

func TestLoadStandby_DefaultsToFifteenWithAnHourCap(t *testing.T) {
	got := loadStandby()
	if got.DefaultMinutes != 15 || got.MaxMinutes != 60 {
		t.Fatalf("%+v", got)
	}
	t.Setenv("APP_STANDBY_DEFAULT_MINUTES", "5")
	t.Setenv("APP_STANDBY_MAX_MINUTES", "30")
	got = loadStandby()
	if got.DefaultMinutes != 5 || got.MaxMinutes != 30 {
		t.Fatalf("%+v", got)
	}
}

func TestValidateStandby_TheDefaultMayNotExceedTheMaxAndBothAreBounded(t *testing.T) {
	cases := map[string]struct {
		def, max int
		ok       bool
	}{
		"defaults":             {15, 60, true},
		"equal":                {30, 30, true},
		"default above max":    {61, 60, false},
		"zero max":             {15, 0, false},
		"invalid value is -1":  {-1, 60, false},
		"max above hard limit": {15, 1441, false},
	}
	for name, tc := range cases {
		c := AppConfig{Standby: StandbyConfig{DefaultMinutes: tc.def, MaxMinutes: tc.max}}
		if err := c.validateStandby(); (err == nil) != tc.ok {
			t.Errorf("%s: err %v, want ok=%v", name, err, tc.ok)
		}
	}
}
