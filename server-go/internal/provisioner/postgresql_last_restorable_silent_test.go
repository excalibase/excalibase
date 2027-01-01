package provisioner

import (
	"context"
	"testing"
	"testing/synctest"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// silentPrimary never answers a question until the caller gives up.
type silentPrimary struct{ *k8s.MockClient }

func (c silentPrimary) ExecInPod(ctx context.Context, _, _, _ string, _ []string) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

// A database that does not answer holds its pause up for the limit and no longer: it is stopped, with no note.
func TestASilentDatabaseIsPausedAfterTheLimit(t *testing.T) {
	mock, prov, _ := pausable(t, "", nil)
	prov.client = silentPrimary{mock}
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		began := time.Now()
		if err := prov.Pause(ctx, pauseTestNS, pauseTestProject); err != nil {
			t.Fatal(err)
		}
		if took := time.Since(began); took != 30*time.Second {
			t.Errorf("the pause took %s, want 30s", took)
		}
	})
	assertAnnotation(t, storedCluster(t, mock), hibernationAnnotation, hibernationOn)
	if note, there := storedCluster(t, mock).GetAnnotations()[lastNote]; there {
		t.Errorf("notes %q", note)
	}
}
