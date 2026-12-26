package service

import (
	"context"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// ShutDatabase is a cluster that can say the database there was rebuilt by a restore that admitted nobody to it.
// It holds nothing a copy would keep, and it cannot be copied: a restore replaces it as it is (EXC-1293).
type ShutDatabase interface {
	NeverOpened(ctx context.Context, inst *domain.DatabaseInstance) (bool, error)
}

// databaseState is the database as it was before a restore changed anything.
type databaseState struct {
	id   string
	gone bool
	// neverOpened is one a restore rebuilt and admitted nobody to (ShutDatabase).
	neverOpened bool
}

// nothingToKeep says no copy is owed before this database is replaced.
func (d databaseState) nothingToKeep() bool { return d.gone || d.neverOpened }

func databaseBefore(ctx context.Context, cluster InPlaceCluster, inst *domain.DatabaseInstance) (databaseState, error) {
	if reviver, ok := cluster.(DatabaseReviver); ok {
		if err := reviver.ReviveDatabase(ctx, inst); err != nil {
			return databaseState{}, fmt.Errorf("start the project's database again: %w", err)
		}
	}
	now, err := databaseNow(ctx, cluster, inst)
	if shut, ok := cluster.(ShutDatabase); ok && err == nil && !now.gone {
		if now.neverOpened, err = shut.NeverOpened(ctx, inst); err != nil {
			err = fmt.Errorf("see whether the database ever opened: %w", err)
		}
	}
	return now, err
}

func databaseNow(ctx context.Context, cluster InPlaceCluster, inst *domain.DatabaseInstance) (databaseState, error) {
	identifier, ok := cluster.(DatabaseIdentifier)
	if !ok {
		return databaseState{}, nil
	}
	id, found, err := identifier.DatabaseIdentity(ctx, inst)
	if err != nil {
		return databaseState{}, fmt.Errorf("identify the database: %w", err)
	}
	return databaseState{id: id, gone: !found}, nil
}

// stillThere reports that before is the database in the cluster now: the
// replace that failed never removed it.
func stillThere(ctx context.Context, cluster InPlaceCluster, inst *domain.DatabaseInstance, before databaseState) (bool, error) {
	if _, ok := cluster.(DatabaseIdentifier); !ok {
		return false, nil
	}
	now, err := databaseNow(ctx, cluster, inst)
	if err != nil {
		return false, err
	}
	return !now.gone && now.id == before.id, nil
}

// leaveAsItWas ends a restore that replaced nothing: the database is open
// again and the project is where it was.
func (r *InPlaceRestore) leaveAsItWas(ctx context.Context, inst *domain.DatabaseInstance, cause error, running bool,
	release func() error) error {
	if running {
		return r.reopen(ctx, inst, cause, release)
	}
	// What cannot be opened stays on record, and the recovery pass tries again.
	_ = release()
	return cause
}
