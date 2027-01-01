// Package fakestore provides in-memory storage.InstanceStore, storage.OrgStore
// and auth.TokenLookup fakes shared by the authorization tests in the
// middleware, handler and cmd/server packages. They live in a non-test file
// so several test binaries can import one implementation instead of each
// carrying its own copy of the 20-method OrgStore surface.
package fakestore

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Instances is an InstanceStore keyed by project id. Err, when set, is
// returned from every lookup so callers can exercise the fail-closed path.
type Instances struct {
	Items map[string]*domain.DatabaseInstance
	Err   error
	// Retired holds the keys of deleted instances: a key is never issued twice.
	Retired map[string]bool
}

// NewInstances returns an empty instance store.
func NewInstances() *Instances {
	return &Instances{Items: map[string]*domain.DatabaseInstance{}}
}

// Create registers the instance, refusing an id that is already taken.
func (s *Instances) Create(inst *domain.DatabaseInstance) error {
	if s.Retired[inst.ProjectID] {
		return storage.ErrDatabaseKeyRetired
	}
	if _, taken := s.Items[inst.ProjectID]; taken {
		return storage.ErrProjectExists
	}
	s.Items[inst.ProjectID] = inst
	return nil
}

// CreateWithinOrgLimit registers the instance only while its org has a free
// slot, through the same rule the real stores apply.
func (s *Instances) CreateWithinOrgLimit(inst *domain.DatabaseInstance, maxProjects int) error {
	if s.Err != nil {
		return s.Err
	}
	if err := storage.AdmitOrgProject(s.Items, inst, maxProjects); err != nil {
		return err
	}
	s.Items[inst.ProjectID] = inst
	return nil
}

// CountOrgProjects reports how many of the org's projects hold a slot.
func (s *Instances) CountOrgProjects(orgID string) (int, error) {
	if s.Err != nil {
		return 0, s.Err
	}
	return storage.CountOrgProjectSlots(s.Items, orgID), nil
}

// OrgSlotHolders lists the projects CountOrgProjects counts.
func (s *Instances) OrgSlotHolders(orgID string) ([]storage.SlotHolder, error) {
	if s.Err != nil {
		return nil, s.Err
	}
	return storage.OrgSlotHolders(s.Items, orgID), nil
}

// Update persists changes to an existing instance, keeping its org.
func (s *Instances) Update(inst *domain.DatabaseInstance) error {
	existing, ok := s.Items[inst.ProjectID]
	if !ok {
		return storage.ErrProjectNotFound
	}
	if err := storage.CheckUpdatable(existing); err != nil {
		return err
	}
	updated := inst.Clone()
	updated.OrgID = existing.OrgID
	updated.NoDatabase = existing.NoDatabase
	s.Items[inst.ProjectID] = updated
	return nil
}

// FindByProjectID returns the stored instance or nil.
// RecordRestoreInterrupted stores why a restore stopped, only on a project
// that is still being restored.
func (s *Instances) RecordRestoreInterrupted(projectID, step, reason string) error {
	existing, ok := s.Items[projectID]
	if !ok {
		return storage.ErrProjectNotFound
	}
	marked := existing.Clone()
	if err := storage.ApplyRestoreInterrupted(marked, step, reason); err != nil {
		return err
	}
	s.Items[projectID] = marked
	return nil
}

// UpdateIfStatus persists only while the row still holds expected.
func (s *Instances) RecordRollbackRetry(projectID, rollbackLog, failureReason, expected string) error {
	stored, ok := s.Items[projectID]
	if !ok {
		return storage.ErrProjectNotFound
	}
	updated, err := storage.ApplyRollbackRetry(stored, rollbackLog, failureReason, expected)
	if err != nil {
		return err
	}
	s.Items[projectID] = updated
	return nil
}

func (s *Instances) UpdateIfStatus(inst *domain.DatabaseInstance, expected string) error {
	existing, ok := s.Items[inst.ProjectID]
	if !ok {
		return storage.ErrProjectNotFound
	}
	if err := storage.CheckUpdatable(existing); err != nil {
		return err
	}
	if existing.Status != expected {
		return storage.ErrProjectStatusChanged
	}
	updated := inst.Clone()
	updated.OrgID = existing.OrgID
	updated.NoDatabase = existing.NoDatabase
	s.Items[inst.ProjectID] = updated
	return nil
}

// UpdateRestoreRun is UpdateIfStatus for a row the run still owns.
func (s *Instances) UpdateRestoreRun(inst *domain.DatabaseInstance, step, rollbackLog string) error {
	existing, ok := s.Items[inst.ProjectID]
	if ok && (existing.CurrentStep != step || existing.RollbackLog != rollbackLog) {
		return storage.ErrProjectStatusChanged
	}
	return s.UpdateIfStatus(inst, string(domain.StatusRestoring))
}

// UpdateIfStatusWithinOrgLimit persists only while the row holds expected
// and, when the write takes a slot back, the org has one free.
func (s *Instances) UpdateIfStatusWithinOrgLimit(inst *domain.DatabaseInstance, expected string, maxProjects int) error {
	if s.Err != nil {
		return s.Err
	}
	if err := storage.AdmitOrgProjectUpdate(s.Items, inst, expected, maxProjects); err != nil {
		return err
	}
	return s.UpdateIfStatus(inst, expected)
}

// RecordPauseAttempt counts a pause about to be tried, refusing a project
// the platform may not serve.
func (s *Instances) RecordPauseAttempt(projectID string, at time.Time) (int, error) {
	existing, ok := s.Items[projectID]
	if !ok {
		return 0, storage.ErrProjectNotFound
	}
	counted := existing.Clone()
	if err := storage.ApplyPauseAttempt(counted, at); err != nil {
		return 0, err
	}
	s.Items[projectID] = counted
	return counted.PauseAttempts, nil
}

func (s *Instances) FindByProjectID(projectID string) (*domain.DatabaseInstance, error) {
	if s.Err != nil {
		return nil, s.Err
	}
	inst, ok := s.Items[projectID]
	if !ok {
		return nil, nil
	}
	found := inst.Clone()
	domain.BackfillInfra(found)
	return found, nil
}

// FindByOwner returns every instance whose OwnerID matches.
func (s *Instances) FindByOwner(ownerID string) ([]*domain.DatabaseInstance, error) {
	out := make([]*domain.DatabaseInstance, 0)
	for _, inst := range s.Items {
		if inst.OwnerID == ownerID {
			out = append(out, backfilled(inst))
		}
	}
	return out, nil
}

// FindAll returns every stored instance.
func (s *Instances) FindAll() ([]*domain.DatabaseInstance, error) {
	out := make([]*domain.DatabaseInstance, 0, len(s.Items))
	for _, inst := range s.Items {
		out = append(out, backfilled(inst))
	}
	return out, nil
}

// Delete removes the instance for the project id.
func (s *Instances) Delete(projectID string) error {
	if _, live := s.Items[projectID]; live {
		if s.Retired == nil {
			s.Retired = map[string]bool{}
		}
		s.Retired[projectID] = true
	}
	delete(s.Items, projectID)
	return nil
}

// DatabaseKeyEverIssued reports whether the key is live or was deleted.
func (s *Instances) DatabaseKeyEverIssued(key string) (bool, error) {
	if s.Err != nil {
		return false, s.Err
	}
	_, live := s.Items[key]
	return live || s.Retired[key], nil
}

// Orgs is an OrgStore that only models org membership and org records; every
// other method is a no-op returning zero values. Members is keyed by org id
// then user id.
type Orgs struct {
	Members map[string]map[string]*domain.OrgMember
	ByID    map[string]*domain.Org
	// Attached is who holds an attachment in each org, whatever the member rows say.
	Attached map[string]map[string]bool
	Err      error
	// AttachErr fails only the read of attachments.
	AttachErr error
}

// NewOrgs returns an empty org store.
func NewOrgs() *Orgs {
	return &Orgs{Members: map[string]map[string]*domain.OrgMember{}, ByID: map[string]*domain.Org{}}
}

// AddOrg records an organisation on the given plan.
func (s *Orgs) AddOrg(orgID string, tier domain.TierType) {
	s.ByID[orgID] = &domain.Org{ID: orgID, Name: orgID, Slug: orgID, Tier: tier}
}

// FindOrgByID returns a copy of the recorded org, or nil when absent.
func (s *Orgs) FindOrgByID(_ context.Context, orgID string) (*domain.Org, error) {
	if s.Err != nil {
		return nil, s.Err
	}
	org, ok := s.ByID[orgID]
	if !ok {
		return nil, nil
	}
	found := *org
	return &found, nil
}

// FindOrgsByUser lists the recorded orgs the user is a member of, with their role.
func (s *Orgs) FindOrgsByUser(_ context.Context, userID string) ([]*domain.Org, error) {
	if s.Err != nil {
		return nil, s.Err
	}
	var orgs []*domain.Org
	for orgID, members := range s.Members {
		member, joined := members[userID]
		org, known := s.ByID[orgID]
		if joined && known {
			found := *org
			found.Role = member.Role
			orgs = append(orgs, &found)
		}
	}
	sort.Slice(orgs, func(i, j int) bool { return orgs[i].ID < orgs[j].ID })
	return orgs, nil
}

// Attach records that userID holds an attachment in orgID, with no member row.
func (s *Orgs) Attach(orgID, userID string) {
	if s.Attached == nil {
		s.Attached = map[string]map[string]bool{}
	}
	if s.Attached[orgID] == nil {
		s.Attached[orgID] = map[string]bool{}
	}
	s.Attached[orgID][userID] = true
}

// FindOrgsByAttachment lists the recorded orgs where the user holds an attachment, with no role.
func (s *Orgs) FindOrgsByAttachment(_ context.Context, userID string) ([]*domain.Org, error) {
	if s.Err != nil {
		return nil, s.Err
	}
	if s.AttachErr != nil {
		return nil, s.AttachErr
	}
	var orgs []*domain.Org
	for orgID, holders := range s.Attached {
		if org, known := s.ByID[orgID]; known && holders[userID] {
			found := *org
			orgs = append(orgs, &found)
		}
	}
	sort.Slice(orgs, func(i, j int) bool { return orgs[i].ID < orgs[j].ID })
	return orgs, nil
}

// AddMember records userID as a member of orgID with the given role.
func (s *Orgs) AddMember(orgID, userID, role string) {
	if s.Members[orgID] == nil {
		s.Members[orgID] = map[string]*domain.OrgMember{}
	}
	s.Members[orgID][userID] = &domain.OrgMember{OrgID: orgID, UserID: userID, Role: role}
}

// GetOrgMember returns the membership row or nil when absent.
func (s *Orgs) GetOrgMember(_ context.Context, orgID, userID string) (*domain.OrgMember, error) {
	if s.Err != nil {
		return nil, s.Err
	}
	return s.Members[orgID][userID], nil
}

// CreateOrgWithOwner records the org and its owner, holding the free cap the
// real store holds.
func (s *Orgs) CreateOrgWithOwner(_ context.Context, org *domain.Org, maxFreeOrgs int) error {
	if s.Err != nil {
		return s.Err
	}
	if maxFreeOrgs > 0 && org.Tier == domain.Free && s.createdBy(org.OwnerID, true) >= maxFreeOrgs {
		return storage.ErrFreeOrgLimitReached
	}
	s.recordOwned(org)
	return nil
}

// EnsurePersonalOrg records the org unless its owner created one already.
func (s *Orgs) EnsurePersonalOrg(_ context.Context, org *domain.Org) (bool, error) {
	if s.Err != nil {
		return false, s.Err
	}
	if s.createdBy(org.OwnerID, false) > 0 {
		return false, nil
	}
	s.recordOwned(org)
	return true, nil
}

func (s *Orgs) createdBy(ownerID string, freeOnly bool) int {
	count := 0
	for _, org := range s.ByID {
		if org.OwnerID == ownerID && (!freeOnly || org.Tier == domain.Free) {
			count++
		}
	}
	return count
}

func (s *Orgs) recordOwned(org *domain.Org) {
	stored := *org
	s.ByID[org.ID] = &stored
	s.AddMember(org.ID, org.OwnerID, domain.OrgRoleOwner)
}

func (s *Orgs) CreateOrg(context.Context, *domain.Org) error               { return nil }
func (s *Orgs) FindOrgBySlug(context.Context, string) (*domain.Org, error) { return nil, nil }
func (s *Orgs) FindAllOrgs(context.Context) ([]*domain.Org, error)         { return nil, nil }
func (s *Orgs) UpdateOrg(context.Context, *domain.Org) error               { return nil }
func (s *Orgs) DeleteOrg(context.Context, string) error                    { return nil }
func (s *Orgs) AddOrgMember(context.Context, *domain.OrgMember) error      { return nil }

// RemoveOrgMember removes the member under the real store's rules.
func (s *Orgs) RemoveOrgMember(_ context.Context, change storage.MemberChange) error {
	if err := storage.MemberChangeRefusal(s.roles(change.OrgID), change, "", s.accountable(change.OrgID)); err != nil {
		return err
	}
	delete(s.Members[change.OrgID], change.UserID)
	return nil
}

// RemovePrincipal and ListRowlessPrincipals: this fake keeps every member as a row.
func (s *Orgs) RemovePrincipal(context.Context, storage.MemberChange) error {
	return storage.ErrOrgMemberNotFound
}

func (s *Orgs) ListRowlessPrincipals(context.Context, string) ([]*storage.RowlessPrincipal, error) {
	return nil, nil
}

// UpdateOrgMemberRole sets the member's role under the real store's rules.
func (s *Orgs) UpdateOrgMemberRole(_ context.Context, change storage.MemberChange, role string) error {
	if err := storage.MemberChangeRefusal(s.roles(change.OrgID), change, role, s.accountable(change.OrgID)); err != nil {
		return err
	}
	s.Members[change.OrgID][change.UserID].Role = role
	return nil
}

func (s *Orgs) accountable(orgID string) string {
	if org, known := s.ByID[orgID]; known {
		return org.OwnerID
	}
	return ""
}

func (s *Orgs) roles(orgID string) map[string]string {
	roles := map[string]string{}
	for userID, member := range s.Members[orgID] {
		roles[userID] = member.Role
	}
	return roles
}

func (s *Orgs) ListOrgMembers(context.Context, string) ([]*domain.OrgMember, error) {
	return nil, nil
}
func (s *Orgs) AddProjectMember(context.Context, *domain.ProjectMember) error { return nil }
func (s *Orgs) RemoveProjectMember(context.Context, string, storage.MemberChange) error {
	return nil
}
func (s *Orgs) UpdateProjectMemberRole(context.Context, string, string, string, string) error {
	return nil
}
func (s *Orgs) ListProjectMembers(context.Context, string) ([]*domain.ProjectMember, error) {
	return nil, nil
}
func (s *Orgs) GetProjectMember(context.Context, string, string) (*domain.ProjectMember, error) {
	return nil, nil
}
func (s *Orgs) CreatePendingInvite(context.Context, *domain.PendingInvite) error  { return nil }
func (s *Orgs) RestorePendingInvite(context.Context, *domain.PendingInvite) error { return nil }
func (s *Orgs) FindPendingInviteByToken(context.Context, string, time.Time) (*domain.PendingInvite, error) {
	return nil, storage.ErrInviteInvalid
}
func (s *Orgs) AcceptPendingInvite(context.Context, string, string, time.Time) (*domain.PendingInvite, error) {
	return nil, storage.ErrInviteInvalid
}
func (s *Orgs) DeletePendingInvite(context.Context, string, int64) error { return nil }
func (s *Orgs) ListPendingInvites(context.Context, string) ([]*domain.PendingInvite, error) {
	return nil, nil
}

// Tokens is an auth.TokenLookup: tokens keyed by hash, users keyed by id.
type Tokens struct {
	ByHash map[string]*domain.AccessToken
	Users  map[string]*domain.User
}

// NewTokens returns an empty token/user lookup.
func NewTokens() *Tokens {
	return &Tokens{ByHash: map[string]*domain.AccessToken{}, Users: map[string]*domain.User{}}
}

// FindByTokenHash returns the token for the hash or nil.
func (s *Tokens) FindByTokenHash(_ context.Context, hash string) (*domain.AccessToken, error) {
	return s.ByHash[hash], nil
}

// CreateToken stores the token under its hash.
func (s *Tokens) CreateToken(_ context.Context, token *domain.AccessToken) error {
	s.ByHash[token.TokenHash] = token
	return nil
}

// ListTokensByProject returns the tokens bound to projectID.
func (s *Tokens) ListTokensByProject(_ context.Context, projectID string) ([]*domain.AccessToken, error) {
	var out []*domain.AccessToken
	for _, token := range s.ByHash {
		if token.ProjectID == projectID {
			out = append(out, token)
		}
	}
	return out, nil
}

// DeleteToken removes the token with that hash.
func (s *Tokens) DeleteToken(_ context.Context, hash string) error {
	delete(s.ByHash, hash)
	return nil
}

// FindUserByID returns the user or an error when unknown, mirroring the
// real store's not-found behaviour.
func (s *Tokens) FindUserByID(_ context.Context, id string) (*domain.User, error) {
	u := s.Users[id]
	if u == nil {
		return nil, storage.ErrUserNotFound
	}
	return u, nil
}

// BeginDeletion claims the project for teardown. See storage.InstanceStore.
func (s *Instances) BeginDeletion(projectID string, deleteBackups *bool) (bool, error) {
	existing, ok := s.Items[projectID]
	if !ok {
		return false, storage.ErrProjectNotFound
	}
	if err := storage.CheckNoReplicas(s.Items, projectID); err != nil {
		return false, err
	}
	claimed := existing.Clone()
	effective, err := storage.ApplyBeginDeletion(claimed, deleteBackups)
	if err != nil {
		return false, err
	}
	s.Items[projectID] = claimed
	return effective, nil
}

// RecordDeletionHeldBy names the sibling that holds a scheduled row. See storage.DeletionHoldRecorder.
func (s *Instances) RecordDeletionHeldBy(projectID, heldBy string) error {
	existing, ok := s.Items[projectID]
	if !ok {
		return storage.ErrProjectNotFound
	}
	held := existing.Clone()
	if err := storage.ApplyDeletionHeldBy(held, heldBy); err != nil {
		return err
	}
	s.Items[projectID] = held
	return nil
}

// RecordDeletionFailure stores how far a teardown got. See storage.InstanceStore.
func (s *Instances) RecordDeletionFailure(projectID string, status domain.ProvisioningStage, step, reason string) error {
	existing, ok := s.Items[projectID]
	if !ok {
		return storage.ErrProjectNotFound
	}
	failed := existing.Clone()
	if err := storage.ApplyDeletionFailure(failed, status, step, reason); err != nil {
		return err
	}
	s.Items[projectID] = failed
	return nil
}

// Users is a storage.UserStore holding the accounts the authorization tests
// need. Only lookups are modelled; the mutating methods answer without
// persisting, which is all a gate-level test asks of them.
type Users struct{ ByID map[string]*domain.User }

// NewUsers returns an empty user store.
func NewUsers() *Users { return &Users{ByID: map[string]*domain.User{}} }

// Add registers the user under its id.
func (s *Users) Add(u *domain.User) { s.ByID[u.ID] = u }

// FindUserByID returns the user or an error when unknown.
func (s *Users) FindUserByID(_ context.Context, id string) (*domain.User, error) {
	u := s.ByID[id]
	if u == nil {
		return nil, storage.ErrUserNotFound
	}
	return u, nil
}

// FindUserByUsername returns the user whose name matches ignoring case, or nil.
func (s *Users) FindUserByUsername(_ context.Context, username string) (*domain.User, error) {
	for _, u := range s.ByID {
		if strings.EqualFold(u.Username, username) {
			return u, nil
		}
	}
	return nil, nil
}

// FindUserByEmail returns the user whose address matches ignoring case, or nil.
func (s *Users) FindUserByEmail(_ context.Context, email string) (*domain.User, error) {
	for _, u := range s.ByID {
		if strings.EqualFold(u.Email, email) {
			return u, nil
		}
	}
	return nil, nil
}

// FindAllUsers returns every registered user.
func (s *Users) FindAllUsers(context.Context) ([]*domain.User, error) {
	out := make([]*domain.User, 0, len(s.ByID))
	for _, u := range s.ByID {
		out = append(out, u)
	}
	return out, nil
}

// HasHumanUser reports whether any registered user is not a service principal.
func (s *Users) HasHumanUser(context.Context) (bool, error) {
	for _, u := range s.ByID {
		if !u.IsService() {
			return true, nil
		}
	}
	return false, nil
}

func (s *Users) CreateUser(_ context.Context, u *domain.User) error {
	s.ByID[u.ID] = u
	return nil
}
func (s *Users) DeleteUser(_ context.Context, id string) error {
	delete(s.ByID, id)
	return nil
}
func (s *Users) UpdateUserPassword(context.Context, string, string) error { return nil }

func (s *Users) RenewPasswordHash(context.Context, string, string, string) error { return nil }

func (s *Users) ChangeUserPassword(context.Context, string, string, int64) (int64, error) {
	return 0, nil
}
func (s *Users) ResetPasswordByLink(context.Context, storage.PasswordResetByLink) (int, error) {
	return 0, nil
}

// RetainedBackups is an in-memory storage.RetainedBackupStore.
type RetainedBackups struct {
	Items map[string]storage.RetainedBackup
}

// NewRetainedBackups returns an empty retained-backup store.
func NewRetainedBackups() *RetainedBackups {
	return &RetainedBackups{Items: map[string]storage.RetainedBackup{}}
}

// RecordRetainedBackups stores the record, replacing an earlier one.
func (s *RetainedBackups) RecordRetainedBackups(r storage.RetainedBackup) error {
	s.Items[r.ProjectID] = r
	return nil
}

// DueRetainedBackups lists records whose purge date has come.
func (s *RetainedBackups) DueRetainedBackups(now time.Time) ([]storage.RetainedBackup, error) {
	var due []storage.RetainedBackup
	for _, r := range s.Items {
		if !r.PurgeAfter.After(now) {
			due = append(due, r)
		}
	}
	return due, nil
}

// DeleteRetainedBackups removes the project's record.
func (s *RetainedBackups) DeleteRetainedBackups(projectID string) error {
	delete(s.Items, projectID)
	return nil
}

// StartDatabaseAdd records the project as building its database.
func (s *Instances) StartDatabaseAdd(inst *domain.DatabaseInstance, from string, maxProjects int) error {
	updated, err := storage.ApplyStartDatabaseAdd(s.Items, inst, from, maxProjects)
	if err != nil {
		return err
	}
	s.Items[inst.ProjectID] = updated
	return nil
}

// ActivateAddedDatabase writes the row and its database in one write.
func (s *Instances) ActivateAddedDatabase(inst *domain.DatabaseInstance, expected string) error {
	return s.applyToRow(inst.ProjectID, func(stored *domain.DatabaseInstance) (*domain.DatabaseInstance, error) {
		return storage.ApplyDatabaseActivated(stored, inst, expected)
	})
}

func (s *Instances) applyToRow(projectID string, apply func(*domain.DatabaseInstance) (*domain.DatabaseInstance, error)) error {
	existing, ok := s.Items[projectID]
	if !ok {
		return storage.ErrProjectNotFound
	}
	updated, err := apply(existing)
	if err != nil {
		return err
	}
	s.Items[projectID] = updated
	return nil
}

func backfilled(inst *domain.DatabaseInstance) *domain.DatabaseInstance {
	copied := inst.Clone()
	domain.BackfillInfra(copied)
	return copied
}

// FindReplicasOf lists the read replicas that stream from a source project.
func (s *Instances) FindReplicasOf(sourceProjectID string) ([]*domain.DatabaseInstance, error) {
	if s.Err != nil {
		return nil, s.Err
	}
	return storage.ReplicasOf(s.Items, sourceProjectID), nil
}

var _ storage.ReplicaReader = (*Instances)(nil)

// CreateReplicaWithinLimit registers a replica while its source has room. See storage.ReplicaAdmitter.
func (s *Instances) CreateReplicaWithinLimit(replica *domain.DatabaseInstance, maxReplicas int) error {
	if s.Err != nil {
		return s.Err
	}
	if err := storage.AdmitReplica(s.Items, replica, maxReplicas); err != nil {
		return err
	}
	s.Items[replica.ProjectID] = replica
	return nil
}

var _ storage.ReplicaAdmitter = (*Instances)(nil)

// PromoteReplica makes a running replica a standalone primary. See storage.ReplicaPromoter.
func (s *Instances) PromoteReplica(projectID string, promotion storage.Promotion, maxProjects int) error {
	if s.Err != nil {
		return s.Err
	}
	promoted, err := storage.AdmitPromotion(s.Items, projectID, promotion, maxProjects)
	if err != nil {
		return err
	}
	s.Items[projectID] = promoted
	return nil
}

var _ storage.ReplicaPromoter = (*Instances)(nil)

var _ storage.PromotionMarkLister = (*Instances)(nil)

// FindMarkedPromotions lists the rows marked as being promoted. See storage.PromotionMarkLister.
func (s *Instances) FindMarkedPromotions() ([]*domain.DatabaseInstance, error) {
	if s.Err != nil {
		return nil, s.Err
	}
	return storage.MarkedPromotions(s.Items), nil
}
