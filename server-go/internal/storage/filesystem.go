package storage

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/security"
)

// FileSystemStore implements InstanceStore using JSON files + AES-256-GCM encryption.
type FileSystemStore struct {
	basePath  string
	encryptor *security.Encryptor
	mu        sync.RWMutex
	cache     map[string]*domain.DatabaseInstance
	// retired holds the keys of deleted projects for this process: a key is never issued twice.
	retired map[string]struct{}
}

func NewFileSystemStore(basePath string) (*FileSystemStore, error) {
	projectsDir := filepath.Join(basePath, "projects")
	if err := os.MkdirAll(projectsDir, 0755); err != nil {
		return nil, fmt.Errorf("create projects dir: %w", err)
	}

	enc, err := security.NewEncryptor(basePath)
	if err != nil {
		return nil, fmt.Errorf("init encryptor: %w", err)
	}

	store := &FileSystemStore{
		basePath:  basePath,
		encryptor: enc,
		cache:     make(map[string]*domain.DatabaseInstance),
		retired:   make(map[string]struct{}),
	}

	if err := store.loadAll(); err != nil {
		return nil, fmt.Errorf("load existing data: %w", err)
	}

	return store, nil
}

// Create registers a new project, refusing an id that is already taken.
func (s *FileSystemStore) Create(inst *domain.DatabaseInstance) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, taken := s.cache[inst.ProjectID]; taken {
		return ErrProjectExists
	}
	if _, retired := s.retired[inst.ProjectID]; retired {
		return ErrDatabaseKeyRetired
	}
	return s.write(inst)
}

// DatabaseKeyEverIssued reports whether the key is live or was deleted by this process.
func (s *FileSystemStore) DatabaseKeyEverIssued(key string) (bool, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	_, live := s.cache[key]
	_, retired := s.retired[key]
	return live || retired, nil
}

// CreateWithinOrgLimit registers a new project only while its organisation has
// a free slot. The store's own lock makes the count and the write one step, so
// two concurrent creates cannot both read the same free slot.
func (s *FileSystemStore) CreateWithinOrgLimit(inst *domain.DatabaseInstance, maxProjects int) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, retired := s.retired[inst.ProjectID]; retired {
		return ErrDatabaseKeyRetired
	}
	if err := AdmitOrgProject(s.cache, inst, maxProjects); err != nil {
		return err
	}
	return s.write(inst)
}

// CountOrgProjects reports how many of the organisation's projects hold a slot.
func (s *FileSystemStore) CountOrgProjects(orgID string) (int, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return CountOrgProjectSlots(s.cache, orgID), nil
}

// OrgSlotHolders lists the projects counted by CountOrgProjects.
func (s *FileSystemStore) OrgSlotHolders(orgID string) ([]SlotHolder, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	return OrgSlotHolders(s.cache, orgID), nil
}

// UpdateIfStatusWithinOrgLimit persists the write only while the row holds
// expected and, when it takes a slot back, the org has one free. See
// InstanceStore.
func (s *FileSystemStore) UpdateIfStatusWithinOrgLimit(inst *domain.DatabaseInstance, expected string, maxProjects int) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := AdmitOrgProjectUpdate(s.cache, inst, expected, maxProjects); err != nil {
		return err
	}
	stored := s.cache[inst.ProjectID]
	updated := inst.Clone()
	updated.OrgID = stored.OrgID
	updated.StorageSize = stored.StorageSize
	updated.NoDatabase = stored.NoDatabase
	return s.write(updated)
}

// Update persists changes to an existing project, keeping the org it was
// created in whatever the caller put on the struct.
func (s *FileSystemStore) Update(inst *domain.DatabaseInstance) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	existing, ok := s.cache[inst.ProjectID]
	if !ok {
		return ErrProjectNotFound
	}
	if err := CheckUpdatable(existing); err != nil {
		return err
	}
	updated := inst.Clone()
	updated.OrgID = existing.OrgID
	updated.StorageSize = existing.StorageSize
	updated.NoDatabase = existing.NoDatabase
	return s.write(updated)
}

// BeginDeletion claims the project for teardown. See InstanceStore.
func (s *FileSystemStore) BeginDeletion(projectID string, deleteBackups *bool) (bool, error) {
	return s.beginDeletion(projectID, deleteBackups, nil)
}

const statusIsFormat = "%w: %s is %s"

// BeginDeletionIfStatus is BeginDeletion that claims the row only while its status is one of allowed.
func (s *FileSystemStore) BeginDeletionIfStatus(projectID string, deleteBackups *bool, allowed ...string) (bool, error) {
	return s.beginDeletion(projectID, deleteBackups, allowed)
}

func (s *FileSystemStore) beginDeletion(projectID string, deleteBackups *bool, allowed []string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	existing, ok := s.cache[projectID]
	if !ok {
		return false, ErrProjectNotFound
	}
	if len(allowed) > 0 && !slices.Contains(allowed, existing.Status) {
		return false, fmt.Errorf(statusIsFormat, ErrProjectStatusChanged, projectID, existing.Status)
	}
	if err := CheckNoReplicas(s.cache, projectID); err != nil {
		return false, err
	}
	claimed := existing.Clone()
	effective, err := ApplyBeginDeletion(claimed, deleteBackups)
	if err != nil {
		return false, err
	}
	return effective, s.write(claimed)
}

// RecordDeletionFailure stores how far a teardown got. See InstanceStore.
func (s *FileSystemStore) RecordDeletionFailure(projectID string, status domain.ProvisioningStage, step, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	existing, ok := s.cache[projectID]
	if !ok {
		return ErrProjectNotFound
	}
	failed := existing.Clone()
	if err := ApplyDeletionFailure(failed, status, step, reason); err != nil {
		return err
	}
	return s.write(failed)
}

var _ DeletionHoldRecorder = (*FileSystemStore)(nil)

// RecordDeletionHeldBy names the sibling that holds a scheduled row. See DeletionHoldRecorder.
func (s *FileSystemStore) RecordDeletionHeldBy(projectID, heldBy string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	existing, ok := s.cache[projectID]
	if !ok {
		return ErrProjectNotFound
	}
	held := existing.Clone()
	if err := ApplyDeletionHeldBy(held, heldBy); err != nil {
		return err
	}
	return s.write(held)
}

// RecordRestoreInterrupted stores why a restore stopped. See InstanceStore.
func (s *FileSystemStore) RecordRestoreInterrupted(projectID, step, reason string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	existing, ok := s.cache[projectID]
	if !ok {
		return ErrProjectNotFound
	}
	marked := existing.Clone()
	if err := ApplyRestoreInterrupted(marked, step, reason); err != nil {
		return err
	}
	return s.write(marked)
}

// RecordRollbackRetry writes what a rollback retry found. See InstanceStore.
func (s *FileSystemStore) RecordRollbackRetry(projectID, rollbackLog, failureReason, expected string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	stored, ok := s.cache[projectID]
	if !ok {
		return ErrProjectNotFound
	}
	updated, err := ApplyRollbackRetry(stored, rollbackLog, failureReason, expected)
	if err != nil {
		return err
	}
	return s.write(updated)
}

// UpdateIfStatus persists only while the row still holds expected. See
// InstanceStore.
func (s *FileSystemStore) UpdateIfStatus(instance *domain.DatabaseInstance, expected string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	stored, ok := s.cache[instance.ProjectID]
	if !ok {
		return ErrProjectNotFound
	}
	if err := CheckUpdatable(stored); err != nil {
		return err
	}
	if stored.Status != expected {
		return fmt.Errorf("%w: %s is %s, expected %s",
			ErrProjectStatusChanged, instance.ProjectID, stored.Status, expected)
	}
	updated := instance.Clone()
	updated.OrgID = stored.OrgID
	updated.StorageSize = stored.StorageSize
	updated.NoDatabase = stored.NoDatabase
	return s.write(updated)
}

// UpdateParametersIfStatus rewrites the recorded tenant parameters. See
// ProjectParametersStore.
func (s *FileSystemStore) UpdateParametersIfStatus(projectID string, parameters map[string]string, expected string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	stored, ok := s.cache[projectID]
	if !ok {
		return ErrProjectNotFound
	}
	if err := CheckUpdatable(stored); err != nil {
		return err
	}
	if stored.Status != expected {
		return fmt.Errorf("%w: %s is %s, expected %s", ErrProjectStatusChanged, projectID, stored.Status, expected)
	}
	tuned := stored.Clone()
	tuned.Parameters = maps.Clone(parameters)
	return s.write(tuned)
}

// UpdateStorageSizeIfStatus records the project's disk. See ProjectDiskStore.
func (s *FileSystemStore) UpdateStorageSizeIfStatus(projectID, size, expected string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	stored, ok := s.cache[projectID]
	if !ok {
		return ErrProjectNotFound
	}
	if err := CheckUpdatable(stored); err != nil {
		return err
	}
	if stored.Status != expected {
		return fmt.Errorf("%w: %s is %s, expected %s", ErrProjectStatusChanged, projectID, stored.Status, expected)
	}
	grown := stored.Clone()
	grown.StorageSize = size
	return s.write(grown)
}

// UpdateCopiesIfStatus records the copies a database runs. See ProjectCopiesStore.
func (s *FileSystemStore) UpdateCopiesIfStatus(projectID string, copies int, expected string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	stored, ok := s.cache[projectID]
	if !ok {
		return ErrProjectNotFound
	}
	if err := CheckUpdatable(stored); err != nil {
		return err
	}
	if stored.Status != expected {
		return fmt.Errorf("%w: %s is %s, expected %s", ErrProjectStatusChanged, projectID, stored.Status, expected)
	}
	changed := stored.Clone()
	changed.Copies = &copies
	return s.write(changed)
}

// FillCopiesIfUnset records copies only on a row that has none. See ProjectCopiesStore.
func (s *FileSystemStore) FillCopiesIfUnset(projectID string, copies int) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	stored, ok := s.cache[projectID]
	if !ok {
		return false, ErrProjectNotFound
	}
	if stored.Copies != nil {
		return false, nil
	}
	changed := stored.Clone()
	changed.Copies = &copies
	return true, s.write(changed)
}

// RecordPauseAttempt counts a pause attempt. See InstanceStore.
func (s *FileSystemStore) RecordPauseAttempt(projectID string, at time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	existing, ok := s.cache[projectID]
	if !ok {
		return 0, ErrProjectNotFound
	}
	counted := existing.Clone()
	if err := ApplyPauseAttempt(counted, at); err != nil {
		return 0, err
	}
	if err := s.write(counted); err != nil {
		return 0, err
	}
	return counted.PauseAttempts, nil
}

// write persists the instance to disk and the cache. Callers hold s.mu.
func (s *FileSystemStore) write(inst *domain.DatabaseInstance) error {
	inst = inst.Clone()
	domain.BackfillInfra(inst)
	dir := s.projectDir(inst.ProjectID)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create project dir: %w", err)
	}

	// Encrypt credentials
	creds := domain.CredentialsData{
		Host:         inst.Host,
		ReadOnlyHost: inst.ReadOnlyHost,
		Port:         derefInt(inst.Port),
		DatabaseName: inst.DatabaseName,
		Username:     inst.Username,
		Password:     inst.Password,
		SSLMode:      inst.SSLMode,
	}
	credsJSON, _ := json.Marshal(creds)
	encrypted, err := s.encryptor.Encrypt(credsJSON)
	if err != nil {
		return fmt.Errorf("encrypt credentials: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "credentials.aes256"), []byte(encrypted), 0600); err != nil {
		return fmt.Errorf("write credentials: %w", err)
	}

	// The instance never serialises its password, so metadata.json carries none.
	metaJSON, _ := json.MarshalIndent(inst, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "metadata.json"), metaJSON, 0644); err != nil {
		return fmt.Errorf("write metadata: %w", err)
	}

	// Keep our own copy: the caller still holds its struct and must not be
	// able to change the stored row by writing through it afterwards.
	s.cache[inst.ProjectID] = inst.Clone()
	return nil
}

func (s *FileSystemStore) FindByProjectID(projectID string) (*domain.DatabaseInstance, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	inst, ok := s.cache[projectID]
	if !ok {
		return nil, nil
	}
	return inst.Clone(), nil
}

func (s *FileSystemStore) FindByOwner(ownerID string) ([]*domain.DatabaseInstance, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	result := make([]*domain.DatabaseInstance, 0)
	for _, inst := range s.cache {
		if inst.OwnerID == ownerID {
			result = append(result, inst.Clone())
		}
	}
	return result, nil
}

func (s *FileSystemStore) FindAll() ([]*domain.DatabaseInstance, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	result := make([]*domain.DatabaseInstance, 0, len(s.cache))
	for _, inst := range s.cache {
		result = append(result, inst.Clone())
	}
	return result, nil
}

var _ PromotionMarkLister = (*FileSystemStore)(nil)

// FindMarkedPromotions lists the rows marked as being promoted. See storage.PromotionMarkLister.
func (s *FileSystemStore) FindMarkedPromotions() ([]*domain.DatabaseInstance, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return markedPromotions(s.cache), nil
}

func (s *FileSystemStore) Delete(projectID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	dir := s.projectDir(projectID)
	if err := os.RemoveAll(dir); err != nil {
		return fmt.Errorf("remove project dir: %w", err)
	}

	if _, live := s.cache[projectID]; live {
		s.retired[projectID] = struct{}{}
	}
	delete(s.cache, projectID)
	return nil
}

func (s *FileSystemStore) projectDir(projectID string) string {
	return filepath.Join(s.basePath, "projects", projectID)
}

func (s *FileSystemStore) loadAll() error {
	projectsDir := filepath.Join(s.basePath, "projects")
	entries, err := os.ReadDir(projectsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if _, err := security.SafePathComponent(entry.Name()); err != nil {
			continue
		}
		dir := filepath.Join(projectsDir, filepath.Base(entry.Name()))
		inst, err := s.loadInstance(dir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "WARN: failed to load %s: %v\n", entry.Name(), err)
			continue
		}
		s.cache[inst.ProjectID] = inst
	}
	return nil
}

func (s *FileSystemStore) loadInstance(dir string) (*domain.DatabaseInstance, error) {
	metaPath := filepath.Join(dir, "metadata.json")
	metaJSON, err := os.ReadFile(metaPath)
	if err != nil {
		return nil, fmt.Errorf("read metadata: %w", err)
	}

	var inst domain.DatabaseInstance
	if err := json.Unmarshal(metaJSON, &inst); err != nil {
		return nil, fmt.Errorf("parse metadata: %w", err)
	}

	// Pre-Phase-0 metadata.json files have no deploymentMode key. Normalize
	// to ModeK8s so callers (BackupAdapter dispatch, in particular) never
	// receive the zero-value "".
	if inst.DeploymentMode == "" {
		inst.DeploymentMode = domain.ModeK8s
	}

	// Decrypt credentials
	credsPath := filepath.Join(dir, "credentials.aes256")
	encrypted, err := os.ReadFile(credsPath)
	if err == nil {
		decrypted, err := s.encryptor.Decrypt(string(encrypted))
		if err == nil {
			var creds domain.CredentialsData
			if json.Unmarshal(decrypted, &creds) == nil {
				inst.Host = creds.Host
				inst.ReadOnlyHost = creds.ReadOnlyHost
				inst.Port = &creds.Port
				inst.DatabaseName = creds.DatabaseName
				inst.Username = creds.Username
				inst.Password = creds.Password
				inst.SSLMode = creds.SSLMode
			}
		}
	}

	domain.BackfillInfra(&inst)
	return &inst, nil
}

func derefInt(p *int) int {
	if p == nil {
		return 0
	}
	return *p
}

// RecordDatabaseChoices writes a new database's create-time choices. See
// ProjectDatabaseStore.
func (s *FileSystemStore) RecordDatabaseChoices(inst *domain.DatabaseInstance, expected string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	stored, ok := s.cache[inst.ProjectID]
	if !ok {
		return ErrProjectNotFound
	}
	updated, err := ApplyDatabaseChoices(stored, inst, expected)
	if err != nil {
		return err
	}
	return s.write(updated)
}

// MarkDatabaseAdded records that the project now has its database. See
// ProjectDatabaseStore.
func (s *FileSystemStore) MarkDatabaseAdded(projectID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	stored, ok := s.cache[projectID]
	if !ok {
		return ErrProjectNotFound
	}
	updated, err := ApplyDatabaseAdded(stored)
	if err != nil {
		return err
	}
	return s.write(updated)
}

// ReopenFailedForDatabase turns a failed project into one without a database.
// See ProjectDatabaseStore.
func (s *FileSystemStore) ReopenFailedForDatabase(projectID string, tier domain.TierType, maxProjects int) error {
	return s.applyToRow(projectID, func(stored *domain.DatabaseInstance) (*domain.DatabaseInstance, error) {
		updated, err := ApplyReopenFailed(stored, tier)
		if err != nil {
			return nil, err
		}
		if err := AdmitReopenedFailed(s.cache, stored, maxProjects); err != nil {
			return nil, err
		}
		return updated, nil
	})
}

// ReturnReopenedToFailed undoes ReopenFailedForDatabase. See ProjectDatabaseStore.
func (s *FileSystemStore) ReturnReopenedToFailed(projectID string) error {
	return s.applyToRow(projectID, ApplyReturnReopened)
}

func (s *FileSystemStore) applyToRow(projectID string, apply func(*domain.DatabaseInstance) (*domain.DatabaseInstance, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	stored, ok := s.cache[projectID]
	if !ok {
		return ErrProjectNotFound
	}
	updated, err := apply(stored)
	if err != nil {
		return err
	}
	return s.write(updated)
}

// FindReplicasOf lists the read replicas that stream from a source project.
func (s *FileSystemStore) FindReplicasOf(sourceProjectID string) ([]*domain.DatabaseInstance, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return ReplicasOf(s.cache, sourceProjectID), nil
}

var _ ReplicaReader = (*FileSystemStore)(nil)

// CreateReplicaWithinLimit registers a replica while its source has room. See ReplicaAdmitter.
func (s *FileSystemStore) CreateReplicaWithinLimit(replica *domain.DatabaseInstance, maxReplicas int) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := AdmitReplica(s.cache, replica, maxReplicas); err != nil {
		return err
	}
	return s.write(replica)
}

var _ ReplicaAdmitter = (*FileSystemStore)(nil)

// PromoteReplica makes a running replica a standalone primary. See ReplicaPromoter.
func (s *FileSystemStore) PromoteReplica(projectID string, promotion Promotion, maxProjects int) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	promoted, err := AdmitPromotion(s.cache, projectID, promotion, maxProjects)
	if err != nil {
		return err
	}
	return s.write(promoted)
}

var _ ReplicaPromoter = (*FileSystemStore)(nil)
