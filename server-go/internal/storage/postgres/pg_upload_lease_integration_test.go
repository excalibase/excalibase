//go:build integration

package postgres

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestUploadLease_OneHolderUntilReleasedOrLapsed(t *testing.T) {
	store, ctx := testStore(t), context.Background()
	upload := "projects/p/buckets/b/.staging/upl_x+" + strings.Repeat("m", 500)
	must := func(got bool, err error, want bool, step string) {
		t.Helper()
		if err != nil || got != want {
			t.Fatalf("%s: got %v %v, want %v", step, got, err, want)
		}
	}
	got, err := store.AcquireUploadLease(ctx, upload, "a", time.Minute)
	must(got, err, true, "first")
	got, err = store.AcquireUploadLease(ctx, upload, "b", time.Minute)
	must(got, err, false, "second holder")
	got, err = store.RenewUploadLease(ctx, upload, "a", time.Minute)
	must(got, err, true, "holder renews")
	got, err = store.RenewUploadLease(ctx, upload, "b", time.Minute)
	must(got, err, false, "another renews")
	if err := store.ReleaseUploadLease(ctx, upload, "b"); err != nil {
		t.Fatal(err)
	}
	got, err = store.AcquireUploadLease(ctx, upload, "b", time.Minute)
	must(got, err, false, "another's release does nothing")
	if err := store.ReleaseUploadLease(ctx, upload, "a"); err != nil {
		t.Fatal(err)
	}
	got, err = store.AcquireUploadLease(ctx, upload, "b", 100*time.Millisecond)
	must(got, err, true, "after release")
	time.Sleep(300 * time.Millisecond)
	got, err = store.AcquireUploadLease(ctx, upload, "c", time.Minute)
	must(got, err, true, "after it lapsed")
	got, err = store.RenewUploadLease(ctx, upload, "b", time.Minute)
	must(got, err, false, "the lapsed holder cannot take it back")
}
