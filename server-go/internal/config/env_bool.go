package config

import (
	"os"
	"strings"
)

// envBool reads a boolean flag. Accepts 1/true/yes/on and 0/false/no/off
// (case-insensitive); unset or unrecognised values yield the fallback.
func envBool(key string, fallback bool) bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	return fallback
}
