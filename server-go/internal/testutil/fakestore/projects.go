package fakestore

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Projects is an in-memory storage.ProjectWriteStore. It passes the same
// contract as the Postgres store (projectstoretest), writes are all-or-nothing
// like a transaction, and ids are minted from a counter in the same shape.
type Projects struct {
	mu        sync.Mutex
	projects  map[string]domain.Project
	databases map[string]string                   // database id to container id
	replicas  map[string]bool                     // database ids that are read replicas
	stubs     map[string]bool                     // database ids that are database-less stubs
	namespace map[string]string                   // database id to the namespace its row holds
	rows      map[string]*domain.DatabaseInstance // database id to the row it was inserted with
	backups   map[string]bool                     // containers a service backup still belongs to
	retained  map[string]storage.BackupChoice     // containers deleted with backups, and what was chosen for them
	minted    int
}

// HoldBackups says a service backup belongs to the container, so a delete of it is refused.
func (p *Projects) HoldBackups(containerID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.backups[containerID] = true
}

// RetainedChoice says what a delete did with the backups of a container it deleted; false when none had any.
func (p *Projects) RetainedChoice(containerID string) (storage.BackupChoice, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	choice, ok := p.retained[containerID]
	return choice, ok
}

// NewProjects returns an empty store.
func NewProjects() *Projects {
	return &Projects{projects: map[string]domain.Project{}, databases: map[string]string{}, replicas: map[string]bool{}, stubs: map[string]bool{}, namespace: map[string]string{}, rows: map[string]*domain.DatabaseInstance{}, backups: map[string]bool{}, retained: map[string]storage.BackupChoice{}}
}

// FindProject reads one container.
func (p *Projects) FindProject(_ context.Context, id string) (*domain.Project, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	found, ok := p.projects[id]
	if !ok {
		return nil, storage.ErrContainerNotFound
	}
	return &found, nil
}

// ProjectForDatabase reads the container that holds a database.
func (p *Projects) ProjectForDatabase(ctx context.Context, databaseID string) (*domain.Project, error) {
	p.mu.Lock()
	container, ok := p.databases[databaseID]
	p.mu.Unlock()
	if !ok {
		return nil, storage.ErrContainerNotFound
	}
	return p.FindProject(ctx, container)
}

// ProjectsOfOrg lists an org's containers, oldest first.
func (p *Projects) ProjectsOfOrg(_ context.Context, orgID string) ([]domain.Project, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []domain.Project
	for _, project := range p.projects {
		if project.OrgID == orgID {
			out = append(out, project)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// DatabasesInProject counts the databases a container holds.
func (p *Projects) DatabasesInProject(_ context.Context, projectID string) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	count := 0
	for _, container := range p.databases {
		if container == projectID {
			count++
		}
	}
	return count, nil
}

// ServicesOfProject lists the databases of a container; the fake holds no apps or sites.
func (p *Projects) ServicesOfProject(_ context.Context, projectID string) ([]domain.ProjectService, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	services := []domain.ProjectService{}
	for id, container := range p.databases {
		if container == projectID {
			services = append(services, domain.ProjectService{Kind: domain.ServiceDatabase, ID: id, Name: id, Status: "ACTIVE", NoDatabase: p.stubs[id]})
		}
	}
	sort.Slice(services, func(i, j int) bool { return services[i].ID < services[j].ID })
	return services, nil
}

// ServicesOfOrg lists the databases of every container of an org.
func (p *Projects) ServicesOfOrg(ctx context.Context, orgID string) (map[string][]domain.ProjectService, error) {
	containers, err := p.ProjectsOfOrg(ctx, orgID)
	if err != nil {
		return nil, err
	}
	services := map[string][]domain.ProjectService{}
	for _, container := range containers {
		held, err := p.ServicesOfProject(ctx, container.ID)
		if err != nil {
			return nil, err
		}
		if len(held) > 0 {
			services[container.ID] = held
		}
	}
	return services, nil
}

// WithV2Writer runs fn against a copy and keeps it only when fn succeeds.
func (p *Projects) WithV2Writer(_ context.Context, fn func(storage.ProjectWriter) error) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	scratch := &fakeWriter{store: p, projects: map[string]domain.Project{}, databases: map[string]string{}, replicas: map[string]bool{}, stubs: map[string]bool{}, namespace: map[string]string{}, rows: map[string]*domain.DatabaseInstance{}, live: true}
	for id, project := range p.projects {
		scratch.projects[id] = project
	}
	for id, container := range p.databases {
		scratch.databases[id] = container
	}
	for id, replica := range p.replicas {
		scratch.replicas[id] = replica
	}
	for id, stub := range p.stubs {
		scratch.stubs[id] = stub
	}
	for id, namespace := range p.namespace {
		scratch.namespace[id] = namespace
	}
	for id, row := range p.rows {
		scratch.rows[id] = row
	}
	scratch.minted = p.minted
	if err := fn(scratch); err != nil {
		return err
	}
	p.projects, p.databases, p.replicas, p.stubs, p.namespace, p.minted = scratch.projects, scratch.databases, scratch.replicas, scratch.stubs, scratch.namespace, scratch.minted
	p.rows = scratch.rows
	return nil
}

// BareProjectWriter is a writer with no transaction: every write is refused.
func (p *Projects) BareProjectWriter() storage.ProjectWriter { return &fakeWriter{store: p} }

type fakeWriter struct {
	store     *Projects
	live      bool
	projects  map[string]domain.Project
	databases map[string]string
	replicas  map[string]bool
	stubs     map[string]bool
	namespace map[string]string
	rows      map[string]*domain.DatabaseInstance
	minted    int
}

const base32Alphabet = "abcdefghijklmnopqrstuvwxyz234567"

func (w *fakeWriter) mint() string {
	w.minted++
	suffix := make([]byte, 12)
	for i, n := 0, w.minted; i < len(suffix); i++ {
		suffix[len(suffix)-1-i] = base32Alphabet[n%32]
		n /= 32
	}
	return "prj-" + string(suffix)
}

func (w *fakeWriter) CreateProject(_ context.Context, project *domain.Project) error {
	if !w.live {
		return storage.ErrV2WriteOutsideTransaction
	}
	if project.ID == "" {
		project.ID = w.mint()
	}
	if _, taken := w.projects[project.ID]; taken {
		return storage.ErrContainerExists
	}
	if project.LegacyID != "" {
		for _, other := range w.projects {
			if other.LegacyID == project.LegacyID {
				return storage.ErrContainerExists
			}
		}
	}
	if project.Status == "" {
		project.Status = domain.ProjectActive
	}
	now := time.Now()
	project.CreatedAt, project.UpdatedAt = now, now
	project.Native = true
	w.projects[project.ID] = *project
	return nil
}

func (w *fakeWriter) CreateProjectWithinLimit(ctx context.Context, project *domain.Project, maxProjects int) error {
	if !w.live {
		return storage.ErrV2WriteOutsideTransaction
	}
	held := 0
	for _, other := range w.projects {
		if other.OrgID == project.OrgID && other.DeletedAt == nil && !slices.Contains(storage.NonSlotContainerStatuses(), string(other.Status)) && !w.holdsOnlyReplicas(other.ID) {
			held++
		}
	}
	if err := storage.CheckOrgProjectSlot(held, maxProjects); err != nil {
		return err
	}
	return w.CreateProject(ctx, project)
}

func (w *fakeWriter) UpdateProject(_ context.Context, project *domain.Project) error {
	if !w.live {
		return storage.ErrV2WriteOutsideTransaction
	}
	current, ok := w.projects[project.ID]
	if !ok {
		return storage.ErrContainerNotFound
	}
	project.LegacyID, project.CreatedAt = current.LegacyID, current.CreatedAt
	project.UpdatedAt = time.Now()
	w.projects[project.ID] = *project
	return nil
}

func (w *fakeWriter) DeleteProject(_ context.Context, id string) error {
	if !w.live {
		return storage.ErrV2WriteOutsideTransaction
	}
	if _, ok := w.projects[id]; !ok {
		return storage.ErrContainerNotFound
	}
	if w.store.backups[id] {
		return storage.ErrContainerHasBackups
	}
	delete(w.projects, id)
	return nil
}

func (w *fakeWriter) DeleteEmptyProject(_ context.Context, id string, choice storage.BackupChoice) error {
	if !w.live {
		return storage.ErrV2WriteOutsideTransaction
	}
	if _, ok := w.projects[id]; !ok {
		return storage.ErrContainerNotFound
	}
	for _, container := range w.databases {
		if container == id {
			return storage.ErrContainerNotEmpty
		}
	}
	if w.store.backups[id] {
		delete(w.store.backups, id)
		w.store.retained[id] = choice
	}
	delete(w.projects, id)
	return nil
}

// InsertContainerDatabase mirrors the Postgres writer: a stub is filled, a second database needs more.
func (w *fakeWriter) InsertContainerDatabase(ctx context.Context, inst *domain.DatabaseInstance, containerID string, more bool) (string, error) {
	if !w.live {
		return "", storage.ErrV2WriteOutsideTransaction
	}
	if project, ok := w.projects[containerID]; !ok || project.OrgID != inst.OrgID || project.Status != domain.ProjectActive {
		return "", storage.ErrContainerNotFound
	}
	stub, databases := "", 0
	for id, container := range w.databases {
		switch {
		case container != containerID || w.replicas[id]:
		case w.stubs[id] && stub == "":
			stub = id
		default:
			databases++
		}
	}
	if databases > 0 && !more {
		return "", fmt.Errorf("container %s: %w", containerID, storage.ErrProjectHasDatabase)
	}
	if stub != "" && !inst.IsReadReplica() {
		// A filled stub is a database from here on, as in the Postgres row.
		delete(w.stubs, stub)
		inst.Namespace = w.namespace[stub]
		return stub, nil
	}
	if !inst.IsReadReplica() {
		var others []string
		for id, container := range w.databases {
			if container == containerID && !w.replicas[id] {
				others = append(others, w.databaseName(id))
			}
		}
		if err := inst.NameBesideOthers(others); err != nil {
			return "", err
		}
	}
	return inst.ProjectID, w.InsertDatabase(ctx, inst, containerID)
}

// databaseName is the name the row holds now.
func (w *fakeWriter) databaseName(id string) string {
	if row, ok := w.rows[id]; ok {
		return row.DatabaseName
	}
	return ""
}

func (w *fakeWriter) InsertDatabase(_ context.Context, inst *domain.DatabaseInstance, projectID string) error {
	if !w.live {
		return storage.ErrV2WriteOutsideTransaction
	}
	if _, taken := w.databases[inst.ProjectID]; taken {
		return storage.ErrProjectExists
	}
	if w.mixesKinds(inst, projectID) {
		return storage.ErrReplicaSharesContainer
	}
	w.databases[inst.ProjectID] = projectID
	w.replicas[inst.ProjectID] = inst.IsReadReplica()
	w.namespace[inst.ProjectID] = inst.Namespace
	w.rows[inst.ProjectID] = inst
	if inst.NoDatabase {
		w.stubs[inst.ProjectID] = true
	}
	return nil
}

// mixesKinds says whether the container already holds a database of the other kind.
func (w *fakeWriter) mixesKinds(inst *domain.DatabaseInstance, containerID string) bool {
	for id, container := range w.databases {
		if container == containerID && w.replicas[id] != inst.IsReadReplica() {
			return true
		}
	}
	return false
}

// holdsOnlyReplicas says whether a container has databases and every one is a read replica: such a
// container holds no project slot (EXC-956).
func (w *fakeWriter) holdsOnlyReplicas(containerID string) bool {
	held := false
	for id, container := range w.databases {
		if container != containerID {
			continue
		}
		if !w.replicas[id] {
			return false
		}
		held = true
	}
	return held
}

func (w *fakeWriter) UpdateDatabase(_ context.Context, inst *domain.DatabaseInstance) error {
	if !w.live {
		return storage.ErrV2WriteOutsideTransaction
	}
	if _, ok := w.databases[inst.ProjectID]; !ok {
		return fmt.Errorf("%w: %s", storage.ErrProjectNotFound, inst.ProjectID)
	}
	return nil
}

// ContainerHoldsReplica says whether a database of the container is a read replica.
func (p *Projects) ContainerHoldsReplica(_ context.Context, containerID string) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for id, container := range p.databases {
		if container == containerID && p.replicas[id] {
			return true, nil
		}
	}
	return false, nil
}

var _ storage.ContainerReplicaChecker = (*Projects)(nil)

// ForgetDatabase drops a database from its container, as deleting the database row does in Postgres.
func (p *Projects) ForgetDatabase(databaseID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.databases, databaseID)
	delete(p.replicas, databaseID)
	delete(p.stubs, databaseID)
	delete(p.namespace, databaseID)
}

// Hold records that a container holds a database row made with it; stub is a row with no database yet.
func (p *Projects) Hold(databaseID, containerID string, stub bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.databases[databaseID] = containerID
	p.stubs[databaseID] = stub
}
