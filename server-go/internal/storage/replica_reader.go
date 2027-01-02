package storage

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// ReplicaReader finds the read replicas that stream from a source project (EXC-956). A store that
// does not hold replicas does not implement it, and a source then has none.
type ReplicaReader interface {
	// FindReplicasOf lists the replicas of the source, whatever their status, ordered by project id.
	FindReplicasOf(sourceProjectID string) ([]*domain.DatabaseInstance, error)
}

// ReplicasOf picks the replicas of a source out of instances keyed by project id, for the stores that
// hold every instance in memory.
func ReplicasOf(instances map[string]*domain.DatabaseInstance, sourceProjectID string) []*domain.DatabaseInstance {
	replicas := []*domain.DatabaseInstance{}
	for _, inst := range instances {
		if inst.IsReadReplica() && inst.SourceProjectID == sourceProjectID {
			replicas = append(replicas, inst)
		}
	}
	sort.Slice(replicas, func(i, j int) bool { return replicas[i].ProjectID < replicas[j].ProjectID })
	return replicas
}

// ContainerInstanceFinder reads one database row by its project id; a project with no row is (nil, nil)
// or an error, as the store reports it.
type ContainerInstanceFinder interface {
	FindByProjectID(projectID string) (*domain.DatabaseInstance, error)
}

var (
	// ErrReplicaLimitReached is a source already holding as many replicas as its plan allows.
	ErrReplicaLimitReached = errors.New("this database has reached its plan's limit of read replicas")
	// ErrSourceHasReplicas refuses deleting a database that read replicas still stream from.
	ErrSourceHasReplicas = errors.New("this database has read replicas: delete them first")
	// ErrDatabaseHoldsProjectApps refuses deleting the database whose namespace is the project's own, where the
	// project's apps run, while the project holds another database that is not itself going (EXC-946).
	ErrDatabaseHoldsProjectApps = errors.New("this database runs alongside the project's apps, so it is deleted last: delete the project's other databases first")
)

// ErrDatabaseHoldsApps refuses deleting a database that has apps or sites filed under it while a sibling
// stays: its delete removes them. Remove them first, or delete the project's last database.
var ErrDatabaseHoldsApps = errors.New("this database still has apps or sites, and deleting it removes them: remove them first")

// DatabaseHoldsAppsError is ErrDatabaseHoldsApps naming the database refused and a sibling that stays.
type DatabaseHoldsAppsError struct {
	ProjectID string
	HeldBy    string
}

func (e *DatabaseHoldsAppsError) Error() string {
	return fmt.Sprintf("%s (%s, beside %s)", ErrDatabaseHoldsApps, e.ProjectID, e.HeldBy)
}

func (e *DatabaseHoldsAppsError) Unwrap() error { return ErrDatabaseHoldsApps }

// CustomerSentence is what the customer reads of this refusal: the ids stay in the log.
func (e *DatabaseHoldsAppsError) CustomerSentence() string { return ErrDatabaseHoldsApps.Error() }

// ErrDatabasesChanged refuses a delete whose caller described the project's databases differently from what
// the store finds: it told the user this was the last database, or that others stay, and that is no longer so.
var ErrDatabasesChanged = errors.New("the project's databases changed since the delete was confirmed: reload and confirm again")

// ErrDatabaseNameTaken refuses a database name another database of the project already has.
var ErrDatabaseNameTaken = domain.ErrDatabaseNameShared

// SiblingChecker answers whether a database of the project, other than projectID, stays: it is not scheduled
// for deletion or being deleted. A store that holds containers answers under the org lock an add and a
// delete take, so the answer is never torn by either.
type SiblingChecker interface {
	SiblingStays(ctx context.Context, projectID string) (bool, error)
}

// AppsNamespaceHeldError is ErrDatabaseHoldsProjectApps naming the database refused and a sibling that holds it.
type AppsNamespaceHeldError struct {
	ProjectID string
	HeldBy    string
}

func (e *AppsNamespaceHeldError) Error() string {
	return fmt.Sprintf("%s (%s is held by %s)", ErrDatabaseHoldsProjectApps, e.ProjectID, e.HeldBy)
}

func (e *AppsNamespaceHeldError) Unwrap() error { return ErrDatabaseHoldsProjectApps }

// CustomerSentence is what the customer reads of this refusal: it names the database to delete first.
func (e *AppsNamespaceHeldError) CustomerSentence() string { return e.Error() }

// DeletionHoldRecorder stores on a scheduled row the sibling that keeps its due deletion from starting
// (EXC-946). Only a row still PENDING_DELETION is written; any other answers ErrProjectStatusChanged.
type DeletionHoldRecorder interface {
	RecordDeletionHeldBy(projectID, heldBy string) error
}

// DeletionCancelChecker answers, before anything of a scheduled row starts again, whether the write of its
// cancel would be refused because the database in its project's own namespace is being deleted (EXC-946).
type DeletionCancelChecker interface {
	CheckDeletionCancel(ctx context.Context, projectID string) error
}

// OrgSlotWriteChecker answers whether UpdateIfStatusWithinOrgLimit would admit the write, writing nothing. A
// project that already holds its slot needs no other, which a count of the organisation alone cannot tell.
type OrgSlotWriteChecker interface {
	CheckUpdateWithinOrgLimit(ctx context.Context, instance *domain.DatabaseInstance, expected string, maxProjects int) error
}

// ReplicaAdmitter registers a read replica only while its source holds fewer than maxReplicas of them. The
// count and the insert are one atomic step, so two creates can never both take the last place, and the
// source is checked in the same step: it exists, is the org's own running primary (EXC-956). A store that
// cannot do this does not implement it, and no replica is admitted on it.
type ReplicaAdmitter interface {
	// CreateReplicaWithinLimit returns ErrReplicaLimitReached when the source is full (a maxReplicas of zero
	// or less is full), ErrReplicaSourceInvalid for a source that is not a running primary of the replica's
	// org, and ErrProjectExists for a taken id.
	CreateReplicaWithinLimit(replica *domain.DatabaseInstance, maxReplicas int) error
}

// HoldsReplicaSlot reports whether a replica holds one of its source's replica slots, by status alone, as the
// in-memory stores see it: a FAILED replica never became ready, so it frees its slot, as a failed project
// does (EXC-1096, orgSlotHoldersSQL). The Postgres store also keeps the slot of a FAILED replica that has a
// major upgrade run on file, which means it was live.
func HoldsReplicaSlot(replica *domain.DatabaseInstance) bool {
	return replica.Status != string(domain.StageFailed)
}

// ReplicaSlotReader lists the replicas that hold a source's replica slots, by the rule the limit counts with.
type ReplicaSlotReader interface {
	ReplicaSlotHolders(sourceProjectID string) ([]*domain.DatabaseInstance, error)
}

// AdmitReplica applies the ReplicaAdmitter rules the in-memory stores share. Callers hold their own lock
// around it and write only on nil.
func AdmitReplica(instances map[string]*domain.DatabaseInstance, replica *domain.DatabaseInstance, maxReplicas int) error {
	if _, taken := instances[replica.ProjectID]; taken {
		return ErrProjectExists
	}
	if err := domain.ValidateReplicaKind(replica); err != nil || !replica.IsReadReplica() {
		return ErrReplicaSourceInvalid
	}
	source := instances[replica.SourceProjectID]
	if source == nil || source.OrgID != replica.OrgID || source.IsReadReplica() || source.Status != string(domain.StatusActive) {
		return ErrReplicaSourceInvalid
	}
	held := 0
	for _, r := range ReplicasOf(instances, source.ProjectID) {
		if HoldsReplicaSlot(r) {
			held++
		}
	}
	if held >= maxReplicas {
		return ErrReplicaLimitReached
	}
	return nil
}

// CheckNoReplicas is the in-memory stores' form of the check BeginDeletion makes under the source's row
// lock: a database that replicas stream from is not claimed for teardown.
func CheckNoReplicas(instances map[string]*domain.DatabaseInstance, projectID string) error {
	if len(ReplicasOf(instances, projectID)) > 0 {
		return fmt.Errorf("%w (%s)", ErrSourceHasReplicas, projectID)
	}
	return nil
}

// ContainerReplicaChecker says whether a project container holds a read replica (EXC-956). A container
// holds replicas or primaries, never both, so a yes means nothing may be deployed into it.
type ContainerReplicaChecker interface {
	ContainerHoldsReplica(ctx context.Context, containerID string) (bool, error)
}
