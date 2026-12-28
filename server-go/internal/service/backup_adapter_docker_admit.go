package service

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/dbscript"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// EXC-1293 on a single host: pg_hba lies in the data directory, so the database rebuilt by a restore in place
// is shut by writing the lines into the backup as it is extracted, before postgres ever starts.

const (
	hbaFileName       = "pg_hba.conf"
	writeBackupFailed = "write the backup: %w"
	dropUnmatched     = "/# excalibase-restore-unmatched$/d"
	closedByAStopEnd  = " # excalibase-restore"
	// removeShutMarker takes the marker out of the data directory, so a restart leaves the database open.
	removeShutMarker = "DO $$ BEGIN EXECUTE format('COPY (SELECT 1) TO PROGRAM %L', " +
		"format('cat >/dev/null && rm -f \"%s/" + provisioner.ShutMarkerFile + "\"', current_setting('data_directory'))); END $$;\n"
)

// admitHBASQL takes out both what shuts a rebuilt database and what a restore's own close left in its backup.
var admitHBASQL = fmt.Sprintf(hbaEditFormat, dropRejectEdit) + fmt.Sprintf(hbaEditFormat, dropUnmatched) +
	removeShutMarker + reloadSQL

var errBackupHasNoHBA = errors.New("the backup holds no pg_hba.conf to shut the database with")

// AdmitCustomers opens the rebuilt database. See InPlaceCluster.
func (a *DockerBackupAdapter) AdmitCustomers(ctx context.Context, inst *domain.DatabaseInstance) error {
	dc, err := a.dockerClient()
	if err != nil {
		return err
	}
	// The same turn as the removal: a later restore's close is taken out here too, so it is not done beside one.
	waiting, cancel := context.WithTimeout(ctx, openingWriteLimit)
	defer cancel()
	done, err := a.openingTurn(waiting, inst.ProjectID)
	if err != nil {
		return fmt.Errorf("open the rebuilt database: %w", err)
	}
	defer done()
	state, err := dc.ContainerState(ctx, provisioner.DatabaseContainerName(inst.ProjectID))
	if err != nil {
		return err
	}
	if !state.Found {
		return errNoRunningCluster
	}
	if err := mayGoOnRemoved(ctx); err != nil {
		return err
	}
	run := containerSQL(dc, state.ID)
	if _, err := run(ctx, admitHBASQL); err != nil {
		return fmt.Errorf("open the rebuilt database: %w", err)
	}
	if err := waitForHBA(ctx, run, "rebuilt database opened", hbaAdmittedSQL); err != nil {
		return fmt.Errorf("see the rebuilt database open: %w", err)
	}
	if !inst.DocumentDB {
		return nil
	}
	if err := provisioner.RestartDocumentDBGateway(ctx, dc, inst.ProjectID); err != nil {
		return fmt.Errorf("start the rebuilt DocumentDB gateway: %w", err)
	}
	return nil
}

// openUnlessShut opens a restored database to the network: a backup taken while a restore held the database
// closed carries that. One rebuilt in place stays shut until its logins match the records.
func openUnlessShut(ctx context.Context, dc provisioner.DockerClient, seeded recovered) error {
	if seeded.spec.shut {
		return nil
	}
	if _, err := dbscript.Psql(ctx, admitHBASQL, dbscript.Run(containerSQL(dc, seeded.containerID))); err != nil {
		return fmt.Errorf("open the restored database: %w", err)
	}
	return nil
}

// toExtract is the base backup as it goes into the data directory.
func toExtract(spec restoreContainerSpec, backup io.Reader) io.ReadCloser {
	if spec.shut {
		return shutBackup(backup)
	}
	return io.NopCloser(backup)
}

// shutBackup is the base backup tar with pg_hba.conf shutting the network. The returned reader fails when the
// backup has no such file.
func shutBackup(backup io.Reader) io.ReadCloser {
	out, in := io.Pipe()
	rewrite := &shutRewrite{PipeReader: out, done: make(chan struct{})}
	go func() {
		defer close(rewrite.done)
		in.CloseWithError(rewriteShut(tar.NewWriter(in), tar.NewReader(backup)))
	}()
	return rewrite
}

// shutRewrite is a backup being rewritten as it is read.
type shutRewrite struct {
	*io.PipeReader
	done chan struct{}
}

// Close ends the rewrite and waits for it, so that the caller may close the backup underneath.
func (r *shutRewrite) Close() error {
	err := r.PipeReader.Close()
	<-r.done
	return err
}

func rewriteShut(to *tar.Writer, from *tar.Reader) error {
	shut := false
	for {
		header, err := from.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read the backup: %w", err)
		}
		held, err := copyShut(to, header, from)
		if err != nil {
			return err
		}
		shut = shut || held
	}
	if !shut {
		return errBackupHasNoHBA
	}
	// DocumentDB writes its pg_hba at every start: the marker is what shuts that one.
	marker := &tar.Header{Name: provisioner.ShutMarkerFile, Mode: 0o644, Typeflag: tar.TypeReg}
	if err := to.WriteHeader(marker); err != nil {
		return fmt.Errorf(writeBackupFailed, err)
	}
	return to.Close()
}

// copyShut writes one entry of the backup and says whether it was pg_hba.conf, shut on the way.
func copyShut(to *tar.Writer, header *tar.Header, from io.Reader) (bool, error) {
	body, isHBA := from, path.Clean(header.Name) == hbaFileName
	if isHBA {
		held, err := shutHBA(from)
		if err != nil {
			return false, err
		}
		header.Size, body = int64(len(held)), bytes.NewReader(held)
	}
	if err := to.WriteHeader(header); err != nil {
		return false, fmt.Errorf(writeBackupFailed, err)
	}
	if _, err := io.Copy(to, body); err != nil {
		return false, fmt.Errorf(writeBackupFailed, err)
	}
	return isHBA, nil
}

// shutHBA puts the shutting lines first, once, whatever the backup already carried.
func shutHBA(file io.Reader) ([]byte, error) {
	raw, err := io.ReadAll(file)
	if err != nil {
		return nil, fmt.Errorf("read %s from the backup: %w", hbaFileName, err)
	}
	lines := provisioner.ShutHBALines()
	for _, line := range strings.SplitAfter(string(raw), "\n") {
		if kept := strings.TrimRight(line, "\n"); !strings.HasSuffix(kept, provisioner.ShutHBAMark) && !strings.HasSuffix(kept, closedByAStopEnd) && kept != "" {
			lines = append(lines, kept)
		}
	}
	return []byte(strings.Join(lines, "\n") + "\n"), nil
}
