package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

// Uploads nobody confirmed and marked containers are taken by our rows, so they stay while those may be older; the check of the
// containers itself goes on.
func TestTheSweepsOfUploadsAndContainersWaitWhileTheDatabaseIsOlder(t *testing.T) {
	for name, older := range map[string]RemovalGate{
		"older":     func(context.Context) (bool, error) { return true, nil },
		"not known": func(context.Context) (bool, error) { return false, errors.New("the cluster does not answer") },
		"all well":  func(context.Context) (bool, error) { return false, nil },
	} {
		want := 0
		if name == "all well" {
			want = 1
		}
		uploads := &fakeUploadReaper{report: storagesvc.ReapReport{}}
		if _, err := NewStorageReaper(StorageReaperConfig{Storage: uploads, Lock: &fakeLeaderLock{}, Logger: quietLogger(), Older: older}).RunOnce(t.Context()); err != nil || len(uploads.calls) != want {
			t.Errorf("%s: uploads swept %d times, %v", name, len(uploads.calls), err)
		}
		checker, containers := &fakeParity{}, &fakeSweeper{}
		job := NewContainerParityJob(checker, NewAlertingService(t.TempDir()), nil)
		job.SetSweeper(containers)
		job.SetRemovalGate(older)
		job.RunOnce(t.Context())
		if containers.count() != want || checker.count() != 1 {
			t.Errorf("%s: containers swept %d times, checked %d times", name, containers.count(), checker.count())
		}
	}
}
