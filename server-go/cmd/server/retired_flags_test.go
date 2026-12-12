package main

import (
	"strings"
	"testing"
)

func TestRetiredFlagWarnings(t *testing.T) {
	env := func(values map[string]string) func(string) string {
		return func(key string) string { return values[key] }
	}
	cases := map[string]struct {
		env  map[string]string
		want []string
	}{
		"nothing set":   {nil, nil},
		"set to true":   {map[string]string{"FEATURE_MAINTENANCEUPDATES": "true", "FEATURE_CRASHLOOPGUARD": "true"}, nil},
		"updates false": {map[string]string{"FEATURE_MAINTENANCEUPDATES": "false"}, []string{"FEATURE_MAINTENANCEUPDATES"}},
		"guard FALSE":   {map[string]string{"FEATURE_CRASHLOOPGUARD": " FALSE "}, []string{"FEATURE_CRASHLOOPGUARD"}},
		"both false":    {map[string]string{"FEATURE_MAINTENANCEUPDATES": "false", "FEATURE_CRASHLOOPGUARD": "false"}, []string{"FEATURE_MAINTENANCEUPDATES", "FEATURE_CRASHLOOPGUARD"}},
	}
	for name, tc := range cases {
		got := retiredFlagWarnings(env(tc.env))
		if len(got) != len(tc.want) {
			t.Errorf("%s: got %v, want %d warnings", name, got, len(tc.want))
			continue
		}
		for i, flag := range tc.want {
			if !strings.Contains(got[i], flag) || !strings.Contains(got[i], "ignored") {
				t.Errorf("%s: warning %q should name %s and say it is ignored", name, got[i], flag)
			}
		}
	}
}
