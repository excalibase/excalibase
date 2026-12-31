package service

import (
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type projectRead struct {
	storage.InstanceStore
	status string
	err    error
}

func (p projectRead) FindByProjectID(string) (*domain.DatabaseInstance, error) {
	if p.err != nil {
		return nil, p.err
	}
	return &domain.DatabaseInstance{Status: p.status}, nil
}

// A release starts an app only when the project can be read and is servable; the owner's start is not this gate's.
func TestAReleaseStartsNothingInAProjectItCannotReadOrServe(t *testing.T) {
	away := errors.New("the database is away")
	for name, tt := range map[string]struct {
		owners  bool
		project projectRead
		want    error
	}{
		"unreadable":         {false, projectRead{err: away}, away},
		"pending deletion":   {false, projectRead{status: string(domain.StatusPendingDeletion)}, apphost.ErrProjectNotServable},
		"being restored":     {false, projectRead{status: string(domain.StatusRestoring)}, apphost.ErrProjectNotYet},
		"paused is served":   {false, projectRead{status: string(domain.StatusPaused)}, nil},
		"the owner's resume": {true, projectRead{err: away}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			if !tt.owners {
				ctx = apphost.ForRelease(ctx)
			}
			s := &AppDeployService{instances: tt.project}
			if err := s.refuseReleaseStart(ctx, "p"); !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
}
