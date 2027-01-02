package service

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// EXC-1561: a paused database shows the latest moment it can be restored to, and a later one is refused at once.

var (
	sourceStoppedAt  = time.Date(2026, 10, 11, 12, 13, 14, 123_456_000, time.UTC)
	firstBackupEnded = time.Date(2026, 10, 10, 12, 0, 30, 0, time.UTC)
)

func pausedSource(t *testing.T, documentDB bool, annotations map[string]string) (*K8sBackupAdapter, *k8s.MockClient, *domain.DatabaseInstance) {
	t.Helper()
	adapter, mock := inPlaceAdapter(t, "completed")
	adapter.SetClock(func() time.Time { return sourceStoppedAt.Add(24 * time.Hour) })
	runningSource(mock, "src-postgres-1", annotations)
	// CloudNativePG 1.30.1 writes the major version before a backup starts and both times when it has finished.
	first := cnpgBackup("first", "src-postgres", "completed", "20261010T120000")
	status := first.Object["status"].(map[string]interface{})
	status["startedAt"], status["stoppedAt"], status["majorVersion"] = "2026-10-10T12:00:00Z", firstBackupEnded.Format(time.RFC3339), int64(17)
	withSourceBackup(mock, first)
	source := backedUpSource()
	source.DocumentDB = documentDB
	return adapter, mock, source
}

func paused(more map[string]string) map[string]string {
	annotations := map[string]string{"cnpg.io/hibernation": "on", "excalibase.io/last-restorable": sourceStoppedAt.Format(time.RFC3339Nano)}
	for key, value := range more {
		annotations[key] = value
	}
	return annotations
}

func TestAPausedDatabaseShowsItsLastMoment(t *testing.T) {
	for _, documentDB := range []bool{false, true} {
		adapter, _, source := pausedSource(t, documentDB, paused(nil))
		window, err := adapter.RestoreWindow(context.Background(), source)
		if err != nil || window == nil {
			t.Fatalf("DocumentDB %v: window %+v %v", documentDB, window, err)
		}
		if !window.Latest.Equal(sourceStoppedAt) || !window.Earliest.Equal(firstBackupEnded) {
			t.Errorf("DocumentDB %v: window %+v", documentDB, window)
		}
	}
}

// An operator from before the field existed wrote no major version; the start of the backup tells it then.
func TestAnOlderBackupOpensTheWindowToo(t *testing.T) {
	adapter, mock, source := pausedSource(t, false, paused(nil))
	delete(mock.CRDs["org-src/first"].Object["status"].(map[string]interface{}), "majorVersion")
	if window, err := adapter.RestoreWindow(context.Background(), source); err != nil || window == nil || !window.Latest.Equal(sourceStoppedAt) {
		t.Errorf("window %+v %v", window, err)
	}
}

func TestAPausedDatabaseIsRestoredUpToItsLastMoment(t *testing.T) {
	reached := []time.Time{sourceStoppedAt, sourceStoppedAt.Truncate(time.Second), sourceStoppedAt.Add(-time.Hour)}
	past := []time.Time{sourceStoppedAt.Add(time.Microsecond), sourceStoppedAt.Add(time.Minute)}
	eachPausedRestore(t, func(t *testing.T, check func(domain.RestoreRequest) error) {
		for _, target := range reached {
			if err := check(domain.RestoreRequest{TargetTime: zoned(target)}); err != nil {
				t.Errorf("%s: %v", target, err)
			}
		}
		for _, target := range past {
			requireRefusedPosition(t, target.String(), check(domain.RestoreRequest{TargetTime: zoned(target)}), "up to 2026-10-11T12:13:14Z")
		}
		if err := check(domain.RestoreRequest{BackupID: "first"}); err != nil {
			t.Errorf("a named backup: %v", err)
		}
	})
}

// eachPausedRestore runs test for a paused Postgres and a paused DocumentDB, in place and into a new project.
func eachPausedRestore(t *testing.T, test func(t *testing.T, check func(domain.RestoreRequest) error)) {
	t.Helper()
	for _, documentDB := range []bool{false, true} {
		for _, mode := range []string{domain.RestoreModeInPlace, domain.RestoreModeNewProject} {
			t.Run(fmt.Sprintf("DocumentDB %v, %s", documentDB, mode), func(t *testing.T) {
				adapter, _, source := pausedSource(t, documentDB, paused(nil))
				test(t, func(req domain.RestoreRequest) error {
					req.Mode = mode
					return adapter.CheckRestoreTarget(context.Background(), source, req)
				})
			})
		}
	}
}

// Without a moment to go by the recovery judges the time, as before.
func TestWithoutANoteTheRecoveryJudgesTheTime(t *testing.T) {
	for name, annotations := range map[string]map[string]string{
		"runs again":        paused(map[string]string{"cnpg.io/hibernation": "off"}),
		"paused before":     {"cnpg.io/hibernation": "on"},
		"no moment in it":   paused(map[string]string{"excalibase.io/last-restorable": "yesterday"}),
		"nothing is stated": nil,
	} {
		adapter, _, source := pausedSource(t, false, annotations)
		if window, err := adapter.RestoreWindow(context.Background(), source); window != nil || err != nil {
			t.Errorf("%s: window %+v %v", name, window, err)
		}
		if err := adapter.CheckRestoreTarget(context.Background(), source, domain.RestoreRequest{TargetTime: zoned(sourceStoppedAt.Add(time.Hour))}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The warm pool stops and starts a serverless database without a note, so an older one says nothing.
func TestAServerlessDatabaseGoesByNoNote(t *testing.T) {
	adapter, mock, source := pausedSource(t, false, paused(nil))
	mock.CRDs["org-src/src-postgres"].SetLabels(map[string]string{k8s.ServerlessLabel: "true"})
	if window, err := adapter.RestoreWindow(context.Background(), source); window != nil || err != nil {
		t.Errorf("window %+v %v", window, err)
	}
}

func TestAClusterThatCannotBeReadHoldsNoRestoreBack(t *testing.T) {
	adapter, mock, source := pausedSource(t, false, paused(nil))
	delete(mock.CRDs, "org-src/src-postgres")
	if err := adapter.CheckRestoreTarget(context.Background(), source, domain.RestoreRequest{TargetTime: zoned(sourceStoppedAt.Add(time.Hour))}); errors.Is(err, ErrRestoreTargetInvalid) {
		t.Errorf("refused: %v", err)
	}
	if window, err := adapter.RestoreWindow(context.Background(), source); window != nil || err != nil {
		t.Errorf("window %+v %v", window, err)
	}
}

// unreadableCluster fails one read of the cluster's API.
type unreadableCluster struct {
	*k8s.MockClient
	exists, list error
}

func (c unreadableCluster) CRDExists(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string) (bool, error) {
	if c.exists != nil {
		return false, c.exists
	}
	return c.MockClient.CRDExists(ctx, gvr, namespace, name)
}

func (c unreadableCluster) ListCRDs(ctx context.Context, gvr schema.GroupVersionResource, namespace string) ([]*unstructured.Unstructured, error) {
	if c.list != nil {
		return nil, c.list
	}
	return c.MockClient.ListCRDs(ctx, gvr, namespace)
}

func TestAReadThatFailsShowsNoLastMomentAndRefusesNothing(t *testing.T) {
	down := errors.New("the API does not answer")
	for name, broken := range map[string]unreadableCluster{"the cluster": {exists: down}, "the backups": {list: down}} {
		adapter, mock, source := pausedSource(t, false, paused(nil))
		broken.MockClient = mock
		adapter.k8sClient = broken
		if window, err := adapter.RestoreWindow(context.Background(), source); window != nil || err != nil {
			t.Errorf("%s: window %+v %v", name, window, err)
		}
		if broken.exists == nil {
			continue
		}
		if err := adapter.refusePastTheStop(context.Background(), source, domain.RestoreRequest{TargetTime: zoned(sourceStoppedAt.Add(time.Hour))}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestABackupThatEndedAfterTheLastMomentOpensNoWindow(t *testing.T) {
	adapter, mock, source := pausedSource(t, false, paused(nil))
	mock.CRDs["org-src/first"].Object["status"].(map[string]interface{})["stoppedAt"] = sourceStoppedAt.Add(time.Minute).Format(time.RFC3339)
	if window, err := adapter.RestoreWindow(context.Background(), source); window != nil || err != nil {
		t.Errorf("window %+v %v", window, err)
	}
}
