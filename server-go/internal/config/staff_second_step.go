package config

import (
	"log"
	"os"
	"strconv"
	"strings"
)

// staffSecondStepEnv turns on, for a self-hosted install, the rule that platform staff must have
// two-step sign-in on before they act (EXC-990). Cloud always has it, whatever this says.
const staffSecondStepEnv = "STUDIO_STAFF_REQUIRE_TWO_STEP"

// StaffSecondStepRequired reports whether platform staff are held at two-step enrolment until they turn
// it on. Only unset or an explicit false (false, 0, f) leaves it off on a self-hosted install; anything
// unrecognised reads as on, so a typo never drops the rule.
func (c AppConfig) StaffSecondStepRequired() bool {
	raw := strings.TrimSpace(os.Getenv(staffSecondStepEnv))
	on, err := strconv.ParseBool(raw)
	off := raw == "" || (err == nil && !on)
	if c.IsCloud() {
		if off && raw != "" {
			log.Printf("WARN: %s=%s is ignored: platform staff always need two-step sign-in on cloud", staffSecondStepEnv, raw)
		}
		return true
	}
	return !off
}
