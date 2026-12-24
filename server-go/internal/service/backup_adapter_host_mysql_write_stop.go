package service

import (
	"context"
	"errors"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// StopWrites turns the server read-only. See DatabaseWriteStopper and
// stopMySQLWrites.
func (a *HostMySQLBackupAdapter) StopWrites(ctx context.Context, inst *domain.DatabaseInstance) error {
	run := a.rootBatch(inst.Namespace)
	if _, err := run(ctx, mysqlAnswersSQL); err != nil {
		return errors.Join(ErrNothingClosed, err)
	}
	return stopMySQLWrites(ctx, run, mysqlHostStopWritesSQL)
}

func (a *HostMySQLBackupAdapter) rootBatch(container string) mysqlRunner {
	return func(ctx context.Context, statements string) (string, error) {
		return a.docker.ExecInContainerStdin(ctx, container, mysqlRootBatch(), statements)
	}
}

// ResumeWrites lets the server take writes again. One that is not running
// keeps the persisted setting, so this fails and is tried again.
func (a *HostMySQLBackupAdapter) ResumeWrites(ctx context.Context, inst *domain.DatabaseInstance) error {
	// By name: a rebuilt database has a new container id.
	state, err := a.docker.ContainerState(ctx, provisioner.MySQLContainerName(inst.ProjectID))
	if err != nil || !state.Found {
		return err
	}
	return resumeMySQLWrites(ctx, a.rootBatch(state.ID), mysqlHostResumeWritesSQL)
}

// DatabaseAnswers asks the server under the project's name. See
// DatabaseWriteStopper.
func (a *HostMySQLBackupAdapter) DatabaseAnswers(ctx context.Context, inst *domain.DatabaseInstance) bool {
	state, err := a.docker.ContainerState(ctx, provisioner.MySQLContainerName(inst.ProjectID))
	if err != nil {
		return true
	}
	if !state.Found || !state.Running {
		return false
	}
	_, err = a.rootBatch(state.ID)(ctx, mysqlAnswersSQL)
	return err == nil
}
