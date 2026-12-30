package service

import (
	"context"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type silentActivity struct {
	storage.ProjectActivityStore
	release chan struct{}
}

func (s silentActivity) TouchProjectActivity(context.Context, string, string, time.Time) error {
	<-s.release
	return nil
}

// EXC-1368: the answer of a function that ran waits behind this write.
func TestActivityRecorder_AWriteNobodyAnswersIsGivenUpAndTriedAgain(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	recorder := NewActivityRecorder(ActivityRecorderConfig{Store: silentActivity{release: release}})
	done := make(chan struct{})
	go func() {
		defer close(done)
		recorder.Record(context.Background(), "p", domain.ActivitySourceFunctionInvoke)
	}()
	select {
	case <-done:
	case <-time.After(activityWriteTimeout + 2*time.Second):
		t.Fatal("Record still waits")
	}
	if recorder.Tracked() != 0 {
		t.Error("the window was used up by a write that did not land")
	}
}
