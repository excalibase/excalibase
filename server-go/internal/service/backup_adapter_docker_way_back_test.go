package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/containerd/errdefs"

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

func (f *fakeDockerClientForAdapter) CopyFromContainer(_ context.Context, _, _ string) (io.ReadCloser, error) {
	if f.neverArchived {
		return nil, fmt.Errorf("no such path: %w", errdefs.ErrNotFound)
	}
	if f.failOn == "copyFrom" {
		return nil, errors.New("copy from failed")
	}
	if f.walArchive == nil {
		return io.NopCloser(strings.NewReader("")), nil
	}
	return io.NopCloser(bytes.NewReader(walArchiveTar(f.walArchive))), nil
}
