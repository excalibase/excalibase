package main

import (
	"fmt"
	"log"
	"strings"
)

// retiredFlags are feature flags that are always on now; setting one to false
// no longer switches the feature off.
var retiredFlags = []string{"FEATURE_MAINTENANCEUPDATES", "FEATURE_CRASHLOOPGUARD"}

// retiredFlagWarnings names each retired flag that is still set to false, so an
// operator who relied on it learns it is ignored.
func retiredFlagWarnings(getenv func(string) string) []string {
	var warnings []string
	for _, flag := range retiredFlags {
		if strings.EqualFold(strings.TrimSpace(getenv(flag)), "false") {
			warnings = append(warnings, fmt.Sprintf("%s=false is ignored: the feature is always on now", flag))
		}
	}
	return warnings
}

// logRetiredFlagWarnings writes the warnings at boot.
func logRetiredFlagWarnings(getenv func(string) string) {
	for _, warning := range retiredFlagWarnings(getenv) {
		log.Println("WARN:", warning)
	}
}
