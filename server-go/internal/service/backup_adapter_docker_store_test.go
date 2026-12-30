package service

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

var errStoreRefused = errors.New("the store is full")

// refusingUploader takes a first part of what it is given and then refuses, as a store that runs full does.
type refusingUploader struct {
	*fakeS3Uploader
	takes int64
}

func (u *refusingUploader) Upload(_ context.Context, _, _ string, body io.Reader) (int64, error) {
	taken, _ := io.CopyN(io.Discard, body, u.takes)
	return taken, errStoreRefused
}

// largeBackup sends more than any store takes in one piece, and stops only at a write that fails.
type largeBackup struct{ *fakeBackupRunner }

func (largeBackup) BasebackupTo(_ context.Context, _ *domain.DatabaseInstance, dst io.Writer) error {
	part := make([]byte, 32<<10)
	for range 1 << 10 {
		if _, err := dst.Write(part); err != nil {
			return err
		}
	}
	return nil
}

// A pause, a resume and a deletion of any project wait for a running backup: one whose store refuses must end,
// be on record as failed and name the store.
func TestABackupWhoseStoreRefusesEnds(t *testing.T) {
	for name, takes := range map[string]int64{"at once": 0, "part way": 100 << 10} {
		t.Run(name, func(t *testing.T) {
			adapter, store, runner, uploader, records := setupDockerAdapter(t)
			inst, _ := store.FindByProjectID("dk-1")
			adapter.runner, adapter.uploader = largeBackup{runner}, &refusingUploader{uploader, takes}
			ended := make(chan error, 1)
			go func() {
				_, err := adapter.TriggerManual(context.Background(), inst)
				ended <- err
			}()
			select {
			case err := <-ended:
				if !errors.Is(err, errStoreRefused) || !strings.HasPrefix(err.Error(), "upload:") {
					t.Fatalf("got %v, want the store's refusal", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the backup is still waited for after 5s")
			}
			if saved, _ := records.ListByProject(context.Background(), "dk-1"); len(saved) != 1 || saved[0].Status != "FAILED" {
				t.Errorf("records %+v", saved)
			}
		})
	}
}
