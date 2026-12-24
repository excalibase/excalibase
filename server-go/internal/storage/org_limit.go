package storage

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// ErrOrgProjectLimitReached is returned when registering a project would take
// an organisation past the number of projects its tier allows. It is the one
// answer every store gives, so the service layer can recognise it without
// knowing which store it is talking to.
var ErrOrgProjectLimitReached = errors.New("organisation has reached its project limit")

// HoldsOrgProjectSlot reports whether a project in this status occupies one of
// its organisation's tier project slots.
//
// Every status holds one except deletion. A project in its 7-day grace period
// (PENDING_DELETION) gave its slot up when it was deleted, so the org can
// create its replacement at once; restoring it takes a slot again (see
// AdmitOrgProjectUpdate). The teardown states keep their row until teardown is
// observed complete, and a stuck teardown must not hold the slot forever.
//
// FAILED holds no slot (owner decision 21 Dec 2026, EXC-1096: "a failed project
// does not count against the plan"). It used to hold one on purpose, because a
// failed provision leaves a project the user can still see, retry or delete; but
// a Free customer whose first attempt failed then could not even try again. A
// failed provision has already run its own rollback (handleProvisionFailure), and
// the plan budget already counts a FAILED project as holding nothing
// (planbudget.ReservedDatabase). Retrying a FAILED project takes a slot again, so
// a retry needs a free one (AdmitOrgProjectUpdate, UpdateIfStatusWithinOrgLimit).
// A container that also holds an app or a site is not a failed project and keeps
// counting, and so does a project that was live and failed later: a failed major
// upgrade leaves the row FAILED with the customer's data in place, and the upgrade
// run on file says so (see orgSlotHoldersSQL). This status-only rule is the one the
// in-memory stores use; they hold no upgrade runs.
func HoldsOrgProjectSlot(status string) bool {
	return status != string(domain.StatusPendingDeletion) && status != string(domain.StageFailed) && !domain.IsDeletionStatus(status)
}

// NonSlotStatuses lists the statuses HoldsOrgProjectSlot rejects, for stores
// that count in SQL rather than in Go.
func NonSlotStatuses() []string {
	return []string{
		string(domain.StatusPendingDeletion),
		string(domain.StatusDeleting),
		string(domain.StatusBackupsPendingDelete),
		string(domain.StageFailed),
	}
}

// NonSlotContainerStatuses is NonSlotStatuses for a project container, which also
// has the DELETED mark the previous binary's delete leaves while apps remain.
func NonSlotContainerStatuses() []string {
	return append(NonSlotStatuses(), string(domain.ProjectDeleted))
}

// CheckOrgProjectSlot reports whether an organisation already holding `held`
// slots may take one more. maxProjects of zero or less means unlimited.
func CheckOrgProjectSlot(held, maxProjects int) error {
	if maxProjects <= 0 || held < maxProjects {
		return nil
	}
	return fmt.Errorf("%w: %d of %d slots held", ErrOrgProjectLimitReached, held, maxProjects)
}

// SlotHolder is one project that holds a slot, as the customer is told about it:
// the name they gave it and its status. Nothing else about it leaves the store.
type SlotHolder struct {
	Name   string
	Status string
}

// OrgSlotHolderStore lists the projects holding an organisation's slots. The
// stores that count slots implement it; the list is exactly what the count counts.
type OrgSlotHolderStore interface {
	OrgSlotHolders(orgID string) ([]SlotHolder, error)
}

// OrgSlotHolders lists the slot-holding projects of one organisation, for the
// stores that hold every instance in memory. It uses the same rule as
// CountOrgProjectSlots, so the list and the count cannot disagree.
func OrgSlotHolders(instances map[string]*domain.DatabaseInstance, orgID string) []SlotHolder {
	var holders []SlotHolder
	for _, inst := range instances {
		if inst.OrgID == orgID && !inst.IsReadReplica() && HoldsOrgProjectSlot(inst.Status) {
			holders = append(holders, SlotHolder{Name: inst.ProjectName, Status: holderStatus(inst)})
		}
	}
	slices.SortFunc(holders, func(a, b SlotHolder) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), strings.Compare(a.Status, b.Status))
	})
	return holders
}

// holderStatus is the status a holder is named with: none for a project without a database, whose row is
// ACTIVE (EXC-1267). One whose database is still being added keeps its own.
func holderStatus(inst *domain.DatabaseInstance) string {
	if inst.NoDatabase && inst.Status == string(domain.StatusActive) {
		return ""
	}
	return inst.Status
}

// CountOrgProjectSlots counts the slot-holding projects of one organisation (a read replica holds none, EXC-956),
// for the stores that hold every instance in memory keyed by project id.
func CountOrgProjectSlots(instances map[string]*domain.DatabaseInstance, orgID string) int {
	held := 0
	for _, inst := range instances {
		if inst.OrgID == orgID && !inst.IsReadReplica() && HoldsOrgProjectSlot(inst.Status) {
			held++
		}
	}
	return held
}

// AdmitOrgProject applies the create rules the in-memory stores share: an id
// another project holds is a conflict, and an organisation with no free slot
// is refused. Callers hold their own lock around it and write only on nil.
func AdmitOrgProject(instances map[string]*domain.DatabaseInstance, inst *domain.DatabaseInstance, maxProjects int) error {
	if _, taken := instances[inst.ProjectID]; taken {
		return ErrProjectExists
	}
	if inst.IsReadReplica() {
		return nil
	}
	return CheckOrgProjectSlot(CountOrgProjectSlots(instances, inst.OrgID), maxProjects)
}

// AdmitOrgProjectUpdate applies the UpdateIfStatusWithinOrgLimit rules the
// in-memory stores share: the row must exist, not be under teardown and still
// hold expected, and a write that moves it back into a slot-holding status
// needs a free slot. Callers hold their own lock around it and write only on nil.
func AdmitOrgProjectUpdate(instances map[string]*domain.DatabaseInstance, inst *domain.DatabaseInstance, expected string, maxProjects int) error {
	stored, ok := instances[inst.ProjectID]
	if !ok {
		return ErrProjectNotFound
	}
	if err := CheckUpdatable(stored); err != nil {
		return err
	}
	if stored.Status != expected {
		return fmt.Errorf("%w: %s is %s, expected %s", ErrProjectStatusChanged, inst.ProjectID, stored.Status, expected)
	}
	if inst.IsReadReplica() || !HoldsOrgProjectSlot(inst.Status) || HoldsOrgProjectSlot(stored.Status) {
		return nil
	}
	return CheckOrgProjectSlot(CountOrgProjectSlots(instances, stored.OrgID), maxProjects)
}

// AdmitReopenedFailed is the slot check of a retried project's StartDatabaseAdd for the
// in-memory stores: a FAILED project holds no slot and the reopened one does,
// so it needs a free one. These stores keep one row per database and count
// each as a project; Postgres counts a project container once, however many
// databases it holds (see orgSlotHoldersSQL). Callers hold their own lock.
func AdmitReopenedFailed(instances map[string]*domain.DatabaseInstance, failed *domain.DatabaseInstance, maxProjects int) error {
	if failed.IsReadReplica() {
		return nil
	}
	return CheckOrgProjectSlot(CountOrgProjectSlots(instances, failed.OrgID), maxProjects)
}
