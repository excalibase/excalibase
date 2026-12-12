package accountdelete

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A store built without the IAM grant refuses every transfer before it reads anything.
func TestTransferOwnershipNeedsTheOwnerGrant(t *testing.T) {
	if _, err := NewPostgresStore(nil).TransferOwnership(context.Background(), "org", "from", "to"); !errors.Is(err, errNoOwnerGrant) {
		t.Fatalf("got %v, want errNoOwnerGrant", err)
	}
}

func TestGrantRefusal(t *testing.T) {
	cases := map[error]error{
		storage.ErrOwnerOnly:         ErrNotAccountableOwner,
		storage.ErrActorNotAllowed:   ErrNotAccountableOwner,
		storage.ErrOrgMemberNotFound: ErrTargetNotEligible,
		storage.ErrUserNotFound:      ErrTargetNotEligible,
	}
	for in, want := range cases {
		if got := grantRefusal(in); !errors.Is(got, want) {
			t.Errorf("%v: got %v, want %v", in, got, want)
		}
	}
	other := errors.New("boom")
	if got := grantRefusal(other); !errors.Is(got, other) || errors.Is(got, ErrTargetNotEligible) || errors.Is(got, ErrNotAccountableOwner) {
		t.Errorf("an unknown error became %v", got)
	}
}
