package postgres

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// What the store will not record is refused before the database is asked, as
// the error a caller can tell from an outage. The store here has no database:
// reaching for one fails the test.
func TestSetSSHTunnelSwitchRefusesBeforeTheDatabase(t *testing.T) {
	on := domain.SSHTunnelSwitch{Enabled: true}
	cases := map[string]struct {
		project, author string
		want            domain.SSHTunnelSwitch
	}{
		"no project":                    {"", "user-1", on},
		"no author":                     {"proj-a", "", on},
		"the exception on a switch off": {"proj-a", "user-1", domain.SSHTunnelSwitch{IgnoresAllowList: true}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recovered := recover(); recovered != nil {
					t.Fatalf("the database was reached: %v", recovered)
				}
			}()
			_, saved, err := (&Store{}).SetSSHTunnelSwitch(context.Background(), tc.project, tc.want, tc.author)
			if !errors.Is(err, domain.ErrInvalidSSHTunnelSwitch) || saved != (domain.SSHTunnelSwitchState{}) {
				t.Fatalf("got %+v, %v", saved, err)
			}
		})
	}
}
