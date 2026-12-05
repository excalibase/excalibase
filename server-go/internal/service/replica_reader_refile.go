package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// refileReplicaReaders replaces, after a rotation that changed the source's read-only login, the copy each live
// replica files of it. A replica is a physical standby, so the new password reaches its database through the
// WAL; the filed record in the replica's own project is the only other place that holds it. It returns the
// replicas whose record could not be replaced, which the caller is told: they keep a password that no longer
// opens the database, and the next rotation files them again.
func (s *ProvisioningService) refileReplicaReaders(ctx context.Context, source *domain.DatabaseInstance, rotated []string) []string {
	if !rotatedReader(rotated) {
		return nil
	}
	replicas, err := s.replicasOf(source.ProjectID)
	if err != nil {
		log.Printf("read replicas of %s: list them to re-file the read-only login: %v", source.ProjectID, err)
		return []string{"(the replicas could not be listed)"}
	}
	current, err := s.vault.Get(vaultCredentialPath(source.ProjectID, roleReader))
	if err != nil {
		log.Printf("read replicas of %s: read the rotated read-only login: %v", source.ProjectID, err)
		return []string{"(the rotated login could not be read)"}
	}
	var stale []string
	for _, replica := range replicas {
		if !holdsLiveReader(replica) {
			continue
		}
		if err := s.refileReplicaReader(replica, current[recordPasswordKey]); err != nil {
			log.Printf("read replica %s: re-file the read-only login after a rotation of %s: %v", replica.ProjectID, source.ProjectID, err)
			stale = append(stale, replica.ProjectID)
		}
	}
	return stale
}

func rotatedReader(rotated []string) bool {
	for _, username := range rotated {
		if username == roleReader {
			return true
		}
	}
	return false
}

// holdsLiveReader is a replica that serves reads, or may again: not one being deleted, and not one whose build
// failed, which never filed a login.
func holdsLiveReader(replica *domain.DatabaseInstance) bool {
	return !domain.IsDeletionStatus(replica.Status) && replica.Status != replicaFailed
}

// refileReplicaReader writes the new password into the replica's filed record. A replica that should have a
// record and has none is an error: it would otherwise stay unreachable with nobody told.
func (s *ProvisioningService) refileReplicaReader(replica *domain.DatabaseInstance, password string) error {
	path := vaultCredentialPath(replica.ProjectID, roleReader)
	record, err := s.vault.Get(path)
	if err != nil || len(record) == 0 {
		if replica.Status == string(domain.StatusProvisioning) {
			// Not filed yet: the builder files the password the source holds when its copy ends.
			return nil
		}
		return fmt.Errorf("read the replica's filed login: %w", errors.Join(err, errNoFiledReaderLogin))
	}
	updated := maps.Clone(record)
	updated[recordPasswordKey] = password
	return s.vault.Put(path, updated)
}

var errNoFiledReaderLogin = errors.New("no read-only login is filed for the replica")
