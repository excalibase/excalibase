package service

import (
	"context"
	"errors"
	"testing"
)

// EXC-1191: the database read says when a copy's bigger disk could not be added.
func TestClusterSettings_SaysWhenTheDiskCouldNotGrow(t *testing.T) {
	svc, store, mock := setupCopiesTest(t)
	inst, err := store.FindByProjectID(testOpsDB)
	if err != nil {
		t.Fatal(err)
	}
	read := func() bool {
		t.Helper()
		settings, err := svc.ClusterSettings(context.Background(), testOpsDB)
		if err != nil {
			t.Fatal(err)
		}
		return settings.DiskGrowFailed
	}
	if read() {
		t.Fatal("a healthy disk reads as failed")
	}
	mock.DiskGrowthStuck = map[string]bool{inst.Namespace + "/cnpg.io/cluster=" + testOpsDBPostgres: true}
	if !read() {
		t.Fatal("a failed growth is not said")
	}
	mock.DiskGrowthErr = errors.New("api down")
	if read() {
		t.Fatal("claims that cannot be read must not be reported as a failure")
	}
}
