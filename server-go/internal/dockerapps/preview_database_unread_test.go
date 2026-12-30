package dockerapps

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/storage"
)

// EXC-1422: a project whose database cannot be looked up is not a project that is gone.

var errLookupDown = errors.New("connection refused")

type unreadScopes struct{ fakeScopes }

func (unreadScopes) NamespaceOf(string) (string, error) {
	return "", storage.ReadFailed("project", errLookupDown)
}

func previewThatNoLongerReads(t *testing.T) *harness {
	h := newHarness(t, nil)
	preview := previewOf(t, "p1")
	preview.PreviewDatabase = true
	h.rollout(preview, "dep-1")
	if err := h.rt.updateRecord(testProject, preview.ID, func(record *appRecord) error {
		record.PreviewDatabase = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return h
}

func TestTheDatabaseIsNotSaidToBeOffThePreviewsNetworkWhenItCannotBeLookedUp(t *testing.T) {
	h := previewThatNoLongerReads(t)
	h.rt.opts.Projects = unreadScopes{}
	if err := h.rt.leavePreviewDatabaseUnlessRead(context.Background(), testProject); !errors.Is(err, errLookupDown) {
		t.Fatalf("answered %v; want the failed lookup", err)
	}
}

func TestAProjectThatIsGoneHasNoDatabaseToTakeOffThePreviewsNetwork(t *testing.T) {
	h := previewThatNoLongerReads(t)
	h.rt.opts.Projects = fakeScopes{}
	if err := h.rt.leavePreviewDatabaseUnlessRead(context.Background(), testProject); err != nil {
		t.Fatal(err)
	}
}

func TestReconcileReportsAPreviewsDatabaseItCannotLookUpAndTakesItOffNextPass(t *testing.T) {
	h := previewThatNoLongerReads(t)
	h.rt.opts.Projects = unreadScopes{}
	if err := h.rt.Reconcile(context.Background()); !errors.Is(err, errLookupDown) {
		t.Fatalf("answered %v; want the failed lookup", err)
	}
	h.rt.opts.Projects = fakeScopes{testDB: testProject}
	if err := h.rt.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, kept := h.engine.networks[previewDatabaseNet]; kept {
		t.Fatal("the database network stayed")
	}
}
