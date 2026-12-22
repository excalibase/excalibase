package service

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func TestNotEnoughNodesNamesTheDatabaseNotThePlan(t *testing.T) {
	message := (&NotEnoughNodesError{Tier: domain.Standard, Instances: 3, Nodes: 1}).Detail()
	if strings.Contains(message, "plan runs") || !strings.Contains(message, "3 database copies") || !strings.Contains(message, "1 machine") {
		t.Errorf("message %q must speak of the copies asked for and the machines there are", message)
	}
}
