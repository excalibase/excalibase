package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// The line lives in pg_hba.conf in the data directory: a container restart
// keeps it, and a copy taken meanwhile carries it, so every restored database
// is opened again. COPY TO PROGRAM runs in the server, where the file is.
const (
	hbaEditFormat = "DO $$ BEGIN EXECUTE format('COPY (SELECT 1) TO PROGRAM %%L', " +
		"format('sed -i \"%s\" \"%%s\"', current_setting('hba_file'))); END $$;\n"
	dropRejectEdit = "/# excalibase-restore$/d"
	addRejectEdit  = "1i host all all all reject # excalibase-restore"
)

var errDockerRestoreNotConfigured = errors.New("docker restore: docker client not configured")

var (
	closeHBASQL  = fmt.Sprintf(hbaEditFormat, dropRejectEdit) + fmt.Sprintf(hbaEditFormat, addRejectEdit)
	reopenHBASQL = fmt.Sprintf(hbaEditFormat, dropRejectEdit) + reloadSQL
)

func (a *DockerBackupAdapter) dockerClient() (provisioner.DockerClient, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.docker == nil {
		return nil, errDockerRestoreNotConfigured
	}
	return a.docker, nil
}

func containerSQL(dc provisioner.DockerClient, container string) superuserSQL {
	return func(ctx context.Context, script string) (string, error) {
		return dc.ExecInContainerStdin(ctx, container, superuserScriptCommand, script)
	}
}

// StopWrites closes the database to the network and ends the sessions that
// were open. See DatabaseWriteStopper.
func (a *DockerBackupAdapter) StopWrites(ctx context.Context, inst *domain.DatabaseInstance) error {
	dc, err := a.dockerClient()
	if err != nil {
		return err
	}
	run := containerSQL(dc, inst.Namespace)
	if _, err := run(ctx, answersSQL); err != nil {
		return errors.Join(ErrNothingClosed, err)
	}
	if _, err := run(ctx, closeHBASQL); err != nil {
		return fmt.Errorf("close pg_hba: %w", err)
	}
	return endNetworkSessions(ctx, run)
}

// ResumeWrites opens a database that is still there. See DatabaseWriteStopper.
func (a *DockerBackupAdapter) ResumeWrites(ctx context.Context, inst *domain.DatabaseInstance) error {
	dc, err := a.dockerClient()
	if err != nil {
		return err
	}
	// By name: a rebuilt database has a new container id.
	state, err := dc.ContainerState(ctx, provisioner.DatabaseContainerName(inst.ProjectID))
	if err != nil || !state.Found {
		return err
	}
	// One that is not running fails here, and is tried again once it runs.
	run := containerSQL(dc, state.ID)
	if _, err := run(ctx, reopenHBASQL); err != nil {
		// A full or broken disk refuses the edit of a file that was never closed.
		if open, rerr := isOpen(ctx, run); rerr == nil && open {
			return nil
		}
		return fmt.Errorf("open the database again: %w", err)
	}
	if err := waitForHBA(ctx, run, "open pg_hba written", hbaOpenSQL); err != nil {
		return fmt.Errorf("see the database open again: %w", err)
	}
	return nil
}

// isOpen loads pg_hba and reports whether it lets the network in.
func isOpen(ctx context.Context, run superuserSQL) (bool, error) {
	if _, err := run(ctx, reloadSQL); err != nil {
		return false, err
	}
	out, err := run(ctx, hbaOpenSQL)
	return strings.TrimSpace(out) == "t", err
}

// DatabaseAnswers asks the container standing under the project's name: the
// row can still name one a failed restore removed. See DatabaseWriteStopper.
func (a *DockerBackupAdapter) DatabaseAnswers(ctx context.Context, inst *domain.DatabaseInstance) bool {
	dc, err := a.dockerClient()
	if err != nil {
		return true
	}
	state, err := dc.ContainerState(ctx, provisioner.DatabaseContainerName(inst.ProjectID))
	if err != nil {
		return true
	}
	if !state.Found || !state.Running {
		return false
	}
	_, err = containerSQL(dc, state.ID)(ctx, answersSQL)
	return err == nil
}
