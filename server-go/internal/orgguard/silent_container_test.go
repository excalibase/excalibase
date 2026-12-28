package orgguard_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type silentContainers struct {
	storage.ProjectReader
	release chan struct{}
}

func (s silentContainers) FindProject(context.Context, string) (*domain.Project, error) {
	<-s.release
	return nil, nil
}

// EXC-1368: the owner of a container is waited for no longer than any other read of the guard.
func TestAContainerOwnerNobodyAnswersForIsRefused(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	guard := containerGuard(t, nil, nil, silentContainers{release: release}).WithLookupTimeout(100 * time.Millisecond)
	done := make(chan error, 1)
	go func() { done <- guard.CheckServing(context.Background(), containerID) }()
	select {
	case err := <-done:
		if !errors.Is(err, orgguard.ErrCheckUnavailable) {
			t.Errorf("CheckServing: %v, want ErrCheckUnavailable", err)
		}
	case <-time.After(2 * time.Second):
		t.Error("still waiting for the container's owner")
	}
}
