package mcpserver

import (
	"strings"
	"testing"
)

func TestDeployFunctionSaysHowToRunOnASchedule(t *testing.T) {
	for _, word := range []string{"cronJobs", "crons.interval", "crons.cron", "crons.daily", "Postgres projects only"} {
		if !strings.Contains(functionContract, word) {
			t.Errorf("deploy_function does not say %q", word)
		}
	}
}
