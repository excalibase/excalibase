package storage

import (
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

var (
	// ErrReplicaNotRunning refuses promoting a replica that is not running: still being copied, failed, paused or
	// going away.
	ErrReplicaNotRunning = errors.New("this read replica is not running, so it cannot be promoted")
	// ErrNotAReplica refuses promoting a database that is no read replica: a primary, or a replica already
	// promoted.
	ErrNotAReplica = errors.New("this database is not a read replica: it is a primary, or it was promoted already")
)

// ReplicaPromoter turns a running read replica into a standalone primary (EXC-956): its kind becomes PRIMARY, it
// names no source, and its owner login is recorded. The checks and the write are one step, so two promotions
// cannot both land and a replica that stopped running meanwhile is refused. The replica then holds an
// organisation project slot like any primary, so a full organisation (maxProjects of zero or less is unlimited)
// is refused with ErrOrgProjectLimitReached and the row stays a replica.
type ReplicaPromoter interface {
	PromoteReplica(projectID, ownerUsername string, maxProjects int) error
}

// AdmitPromotion applies the PromoteReplica rules the in-memory stores share and returns the row as it is
// once promoted. Callers hold their own lock around it and write only on nil.
func AdmitPromotion(instances map[string]*domain.DatabaseInstance, projectID, ownerUsername string, maxProjects int) (*domain.DatabaseInstance, error) {
	stored, ok := instances[projectID]
	if !ok {
		return nil, ErrProjectNotFound
	}
	if !stored.IsReadReplica() {
		return nil, fmt.Errorf("%w (%s)", ErrNotAReplica, projectID)
	}
	if stored.Status != string(domain.StatusActive) {
		return nil, fmt.Errorf("%w (%s is %s)", ErrReplicaNotRunning, projectID, stored.Status)
	}
	if err := CheckOrgProjectSlot(CountOrgProjectSlots(instances, stored.OrgID), maxProjects); err != nil {
		return nil, err
	}
	promoted := stored.Clone()
	promoted.Kind, promoted.SourceProjectID, promoted.Username = domain.KindPrimary, "", ownerUsername
	return promoted, nil
}
