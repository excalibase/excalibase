package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	custommw "github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/projectdb"
	storagesvc "github.com/excalibase/provisioning-poc/internal/storagesvc"
)

// What a test hands in so that it does not sit out the server's own waits.

// cheapPasswords is for tests that count sign-ins one after another. A test of
// what password work costs, or of many sign-ins at once, must not use it.
func cheapPasswords(t *testing.T) {
	t.Helper()
	t.Cleanup(auth.CheapPasswordsForTests())
}

// shortLookups is for tests of a read nobody answers.
func shortLookups(t *testing.T) {
	t.Helper()
	previous := callLookupTimeout
	callLookupTimeout = 500 * time.Millisecond
	t.Cleanup(func() { callLookupTimeout = previous })
}

// shortRealtimeIO is shortLookups for a project database that does not answer.
func shortRealtimeIO(t *testing.T) {
	t.Helper()
	previous := realtimeIOTimeout
	realtimeIOTimeout = 500 * time.Millisecond
	t.Cleanup(func() { realtimeIOTimeout = previous })
}

// retryAtOnce tries a store call as often as the server does, with no pause between.
func retryAtOnce() aws.Retryer {
	return retry.NewStandard(func(o *retry.StandardOptions) {
		o.Backoff = retry.BackoffDelayerFunc(func(int, error) (time.Duration, error) { return 0, nil })
	})
}

// Nothing else says what a server waits now that tests hand in less.
func TestAServerStillWaitsAsLongAsItDid(t *testing.T) {
	if callLookupTimeout != 5*time.Second {
		t.Errorf("a lookup is given %s, want 5s", callLookupTimeout)
	}
	if realtimeIOTimeout != projectdb.ProbeIOTimeout {
		t.Errorf("a realtime read is given %s, want %s", realtimeIOTimeout, projectdb.ProbeIOTimeout)
	}
}

func TestTheLookupBoundHandedInIsTheOneWaited(t *testing.T) {
	shortLookups(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	started := time.Now()
	_, err := targetIsReplica(r, &custommw.ProjectAccess{Container: &domain.Project{ID: "prj-a"}}, silentHolder{release: release})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v, want the wait given up", err)
	}
	if took := time.Since(started); took > 3*time.Second {
		t.Errorf("gave up after %s, not after the %s handed in", took, callLookupTimeout)
	}
}

func TestAStoreCallHandedNoPauseIsStillTriedThreeTimes(t *testing.T) {
	var asked atomic.Int32
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(failing.Close)
	r2, err := storagesvc.NewR2Client(storagesvc.R2Config{AccessKeyID: "k", SecretAccessKey: "s",
		Endpoint: failing.URL, Bucket: testPlatformBucket, Retryer: retryAtOnce})
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	if err := r2.DeleteObject(context.Background(), "proj-s", "bkt_1", "k"); err == nil {
		t.Fatal("a store that only fails answered as if it did not")
	}
	if got := asked.Load(); got != 3 {
		t.Errorf("the store was asked %d times, want 3", got)
	}
	if took := time.Since(started); took > time.Second {
		t.Errorf("took %s with no pause between the tries", took)
	}
}
