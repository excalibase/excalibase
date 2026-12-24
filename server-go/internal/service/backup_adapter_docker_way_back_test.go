package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// The way back from a restore that failed early meets a database that never had an archive to ship.
func TestOnlyADatabaseThatNeverHadAnArchiveIsReplacedWithoutShippingIt(t *testing.T) {
	cases := map[string]struct {
		spoil    func(*fakeDockerClientForAdapter)
		replaced bool
	}{
		"it never had one":      {func(dc *fakeDockerClientForAdapter) { dc.neverArchived = true }, true},
		"it cannot be read":     {func(dc *fakeDockerClientForAdapter) { dc.failOn = "copyFrom" }, false},
		"it is there and reads": {func(*fakeDockerClientForAdapter) {}, true},
	}
	for name, tc := range cases {
		f := newInPlaceFixture(t)
		ctx := context.Background()
		target, err := f.adapter.InPlaceRecoveryTarget(ctx, f.inst, domain.RestoreRequest{})
		if err != nil {
			t.Fatal(err)
		}
		tc.spoil(f.dc)
		err = f.adapter.ReplaceDatabase(ctx, f.inst, target)
		if tc.replaced && (err != nil || len(f.dc.removed) == 0) {
			t.Errorf("%s: %v, removed %v", name, err, f.dc.removed)
		}
		if !tc.replaced && (!errors.Is(err, ErrDatabaseNotReplaced) || len(f.dc.removed) != 0) {
			t.Errorf("%s: %v, removed %v, want it kept", name, err, f.dc.removed)
		}
	}
}
