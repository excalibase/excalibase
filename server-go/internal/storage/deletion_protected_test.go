package storage

import (
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

func TestCheckNotProtected(t *testing.T) {
	for name, tc := range map[string]struct {
		status    domain.ProvisioningStage
		protected bool
		refused   bool
	}{
		"protected and running":         {domain.StatusActive, true, true},
		"protected and scheduled":       {domain.StatusPendingDeletion, true, true},
		"protected, its deletion began": {domain.StatusDeleting, true, false},
		"not protected":                 {domain.StatusActive, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			if err := CheckNotProtected("proj-1", string(tc.status), tc.protected); errors.Is(err, ErrDeletionProtected) != tc.refused {
				t.Fatalf("got %v, want refused %t", err, tc.refused)
			}
		})
	}
}
