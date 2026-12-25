package handler

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-1290: the release is read when it is needed, and a read that fails keeps what was last read, so one
// failed read does not let an earlier release put its image back.
func TestTheReleaseIsReadWhenNeededAndAFailedReadKeepsTheLast(t *testing.T) {
	h := &FunctionHandler{}
	answer, fail := k8s.ReleaseStamp{Install: "a", Revision: 1}, error(nil)
	h.SetRuntimeReleaseSource(func(context.Context) (k8s.ReleaseStamp, error) { return answer, fail })
	if got := h.releaseNow(); got != answer {
		t.Fatalf("first read %+v", got)
	}
	// A rollback renumbers the pod's own ReplicaSet.
	answer.Revision, h.releaseReadAt = 3, time.Time{}
	if got := h.releaseNow(); got.Revision != 3 {
		t.Fatalf("after a rollback %+v", got)
	}
	fail, h.releaseReadAt = errors.New("cluster hiccup"), time.Time{}
	answer = k8s.ReleaseStamp{}
	if got := h.releaseNow(); got.Revision != 3 {
		t.Fatalf("after a failed read %+v", got)
	}
}

// A cluster that refuses the read (no Role yet) is not asked again on every call.
func TestAFailedReadOfTheReleaseIsRemembered(t *testing.T) {
	h, reads := &FunctionHandler{}, 0
	h.SetRuntimeReleaseSource(func(context.Context) (k8s.ReleaseStamp, error) {
		reads++
		return k8s.ReleaseStamp{}, errors.New("forbidden")
	})
	for range 3 {
		if got := h.releaseNow(); got != (k8s.ReleaseStamp{}) {
			t.Fatalf("release %+v, want none", got)
		}
	}
	if reads != 1 {
		t.Fatalf("read %d times, want 1", reads)
	}
	h.releaseReadAt = time.Now().Add(-releaseReadEvery)
	h.releaseNow()
	if reads != 2 {
		t.Fatalf("read %d times after the wait, want 2", reads)
	}
}
