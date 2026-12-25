package handler

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
)

func TestAProjectSaysWhetherAResumeWouldAct(t *testing.T) {
	at := time.Now().Add(time.Hour)
	later := &at
	said := service.LastBackupSentences()[5]
	cases := []struct {
		name string
		inst domain.DatabaseInstance
		want bool
	}{
		{"paused", domain.DatabaseInstance{Status: "PAUSED"}, true},
		{"stopped with no backup", domain.DatabaseInstance{Status: "PAUSING", FailureReason: said}, true},
		{"a deletion left to the customer", domain.DatabaseInstance{Status: "PAUSING", PauseReason: "left_to_customer", FailureReason: "x"}, true},
		{"a deletion not finished", domain.DatabaseInstance{Status: "PAUSING", PauseReason: "deletion", DeletionScheduledAt: later, FailureReason: "x"}, true},
		{"a deletion's pause under way", domain.DatabaseInstance{Status: "PAUSING", PauseReason: "deletion", DeletionScheduledAt: later}, false},
		{"an ordinary failed pause", domain.DatabaseInstance{Status: "PAUSING", PauseReason: "manual", FailureReason: "x"}, false},
		{"active", domain.DatabaseInstance{Status: "ACTIVE"}, false},
	}
	for _, c := range cases {
		if got := visibleTo(context.Background(), &c.inst).CanResume; got != c.want {
			t.Errorf("%s: canResume %t, want %t", c.name, got, c.want)
		}
	}
}
