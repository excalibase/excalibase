package service

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// Realtime on DocumentDB projects (EXC-929). A project is set up for it when
// its DocumentDB database holds the realtime SQL's publication, owned by the
// superuser: a new project gets it from the cluster's initdb or the
// container's bootstrap while the feature is on, an existing one from
// EnableDocumentDBRealtime. Only a project set up for it runs a document
// watcher, and only while the feature is on.

// OperationDocumentDBRealtime is the lease setting a project up holds.
const OperationDocumentDBRealtime ProjectOperation = "documentdb realtime"

const documentDBRealtimeStep = "set up documentdb realtime"

// The document watcher's requests, as the watcher chart sets them.
const (
	documentWatcherCPUMilli = 50
	documentWatcherMemBytes = 128 * 1024 * 1024
)

var (
	// ErrDocumentDBRealtimeNotDocumentDB refuses a project without documents.
	ErrDocumentDBRealtimeNotDocumentDB = errors.New("realtime on documents needs a DocumentDB project")
	// ErrDocumentDBRealtimeNeedsRestart refuses a restart the caller did not allow.
	ErrDocumentDBRealtimeNeedsRestart = provisioner.ErrDocumentDBRealtimeNeedsRestart
	// ErrDocumentDBNotDecodingLogically is a Kubernetes cluster that does not
	// decode logically, which CloudNativePG does unless told otherwise and
	// which no tenant may change: it is reported, never restarted around.
	ErrDocumentDBNotDecodingLogically = errors.New("the project's cluster does not decode logically (wal_level is not logical)")
)

// DocumentDBRealtimeResult is what setting a project up did.
type DocumentDBRealtimeResult struct {
	// Restarted is true when the database restarted once to decode logically.
	Restarted bool `json:"restarted"`
}

// dockerDocumentDBRealtime is a single host's half of setting a project up.
type dockerDocumentDBRealtime interface {
	EnableDocumentDBRealtime(ctx context.Context, projectID, containerID, walCap string, allowRestart bool) (bool, error)
	DeployDocumentWatcher(ctx context.Context, spec provisioner.WatcherSpec) error
}

// clusterDocumentWatcher is Kubernetes' document watcher.
type clusterDocumentWatcher interface {
	DeployDocumentWatcher(ctx context.Context, spec provisioner.WatcherSpec) error
}

func (s *ProvisioningService) documentDBRealtimeOn(ctx context.Context) bool {
	return features.Enabled(ctx, s.flags, features.DocumentDBRealtime)
}

// EnableDocumentDBRealtime sets an existing DocumentDB project up for
// realtime: logical decoding (a single host may need one restart, which
// allowRestart permits), whole old images on every collection table, the
// publication and the watcher's grants, then the document watcher. Every
// table is FULL before the watcher's slot exists, so no early delete is
// withheld. Running it again changes nothing.
func (s *ProvisioningService) EnableDocumentDBRealtime(ctx context.Context, projectID string, allowRestart bool) (DocumentDBRealtimeResult, error) {
	if err := s.orgGuard.CheckProject(ctx, projectID); err != nil {
		return DocumentDBRealtimeResult{}, err
	}
	inst, release, err := s.holdProject(ctx, projectID, OperationDocumentDBRealtime, requireActive)
	if err != nil {
		return DocumentDBRealtimeResult{}, err
	}
	defer release()
	if !inst.DocumentDB {
		return DocumentDBRealtimeResult{}, ErrDocumentDBRealtimeNotDocumentDB
	}
	if err := s.documentWatcherImageSet(); err != nil {
		return DocumentDBRealtimeResult{}, err
	}
	if err := s.requireRoomForDocumentWatcher(ctx, inst); err != nil {
		return DocumentDBRealtimeResult{}, err
	}
	restarted, err := s.decodeDocumentsLogically(ctx, inst, allowRestart)
	if err != nil {
		return DocumentDBRealtimeResult{Restarted: restarted}, err
	}
	primary, err := s.currentPrimary(ctx, inst)
	if err != nil {
		return DocumentDBRealtimeResult{Restarted: restarted}, err
	}
	if err := s.applyDocumentDBRealtimeSQL(ctx, inst.Namespace, primary); err != nil {
		return DocumentDBRealtimeResult{Restarted: restarted}, err
	}
	log.Printf("documentdb realtime: project %s set up (restarted=%t)", inst.ProjectID, restarted)
	// Both watchers are redeployed together, so one bus identity is minted.
	if err := s.RestartReplication(ctx, inst); err != nil {
		return DocumentDBRealtimeResult{Restarted: restarted}, fmt.Errorf("start the document watcher: %w", err)
	}
	return DocumentDBRealtimeResult{Restarted: restarted}, nil
}

// decodeDocumentsLogically makes the project's database decode logically.
func (s *ProvisioningService) decodeDocumentsLogically(ctx context.Context, inst *domain.DatabaseInstance, allowRestart bool) (bool, error) {
	if inst.DeploymentMode == domain.ModeDocker {
		docker, err := s.singleHostDocumentDBRealtime()
		if err != nil {
			return false, err
		}
		return docker.EnableDocumentDBRealtime(ctx, inst.ProjectID, inst.Namespace, slotWALCapOf(inst), allowRestart)
	}
	if err := s.requireKubernetes(inst); err != nil {
		return false, err
	}
	run, err := s.primaryPsql(ctx, inst)
	if err != nil {
		return false, err
	}
	out, err := run(ctx, documentDBPsqlQuery("SHOW wal_level"), "")
	if err != nil {
		return false, fmt.Errorf("read wal_level: %w", err)
	}
	if lastOutputLine(out) != "logical" {
		return false, ErrDocumentDBNotDecodingLogically
	}
	return false, nil
}

// slotWALCapOf caps the WAL a stalled slot holds by the project's disk, as a
// new project's is, or leaves postgres' own limit when the disk is unknown.
func slotWALCapOf(inst *domain.DatabaseInstance) string {
	walCap, err := config.TierConfig{StorageSize: inst.StorageSize}.SlotWALKeepSize()
	if err != nil {
		return ""
	}
	return walCap
}

// applyDocumentDBRealtimeSQL runs the realtime SQL as the superuser in the
// DocumentDB database, one statement per psql, as enableDocumentDB does.
func (s *ProvisioningService) applyDocumentDBRealtimeSQL(ctx context.Context, namespace, primary string) error {
	for _, statement := range config.DocumentDBRealtimeSQL() {
		if err := s.execRoleSQL(ctx, namespace, primary, documentDBPsql(config.DocumentDBDatabase, statement)); err != nil {
			return fmt.Errorf(documentDBRealtimeStep+": %w", err)
		}
	}
	return nil
}

// documentDBRealtimeSetUp reports whether the project's DocumentDB database
// holds the realtime publication.
func (s *ProvisioningService) documentDBRealtimeSetUp(ctx context.Context, namespace, primary string) (bool, error) {
	out, err := s.roleSQLExecer(namespace, primary)(ctx, documentDBPsqlQuery(config.DocumentDBRealtimePublicationCheckSQL), "")
	if err != nil {
		return false, fmt.Errorf("read whether documentdb realtime is set up: %w", err)
	}
	return lastOutputLine(out) == "t", nil
}

// documentDBPsqlQuery is documentDBPsql reading one unaligned answer.
func documentDBPsqlQuery(statement string) []string {
	cmd := documentDBPsql(config.DocumentDBDatabase, statement)
	return append([]string{cmd[0], "-X", "-At"}, cmd[1:]...)
}

// deployDocumentWatcherIfSetUp starts a DocumentDB project's document watcher
// when the feature is on and the project is set up for it, after converging
// the realtime SQL (the watcher's grants follow a role a restore recreated).
// deploy starts it with the watcher spec the row watcher got.
func (s *ProvisioningService) deployDocumentWatcherIfSetUp(ctx context.Context, documentDB bool, namespace, primary string, deploy func() error) error {
	if !documentDB || !s.documentDBRealtimeOn(ctx) {
		return nil
	}
	setUp, err := s.documentDBRealtimeSetUp(ctx, namespace, primary)
	if err != nil || !setUp {
		return err
	}
	if err := s.applyDocumentDBRealtimeSQL(ctx, namespace, primary); err != nil {
		return err
	}
	return deploy()
}

func (s *ProvisioningService) singleHostDocumentDBRealtime() (dockerDocumentDBRealtime, error) {
	pg, err := s.singleHostProvisioner()
	if err != nil {
		return nil, err
	}
	return pg, nil
}

// requireRoomForDocumentWatcher refuses, on Kubernetes, a set-up the cluster
// has no room for: it adds the document watcher's pod. Best-effort as the
// provision's check: a capacity that cannot be read does not block.
func (s *ProvisioningService) requireRoomForDocumentWatcher(ctx context.Context, inst *domain.DatabaseInstance) error {
	if inst.DeploymentMode == domain.ModeDocker || s.k8sClient == nil {
		return nil
	}
	capacity, err := s.k8sClient.GetClusterCapacity(ctx)
	if err != nil || capacity.AllocatableCPUMilli == 0 || capacity.AllocatableMemBytes == 0 {
		return nil
	}
	if s.documentWatcherAlreadyPlaced(ctx, inst) {
		return nil
	}
	capacity.HeadroomPercent = s.capacityHeadroomPercent
	if err := requirePodSlots(capacity, 1, "the document watcher"); err != nil {
		return err
	}
	if capacity.FreeCPUMilli() < documentWatcherCPUMilli || capacity.FreeMemBytes() < documentWatcherMemBytes {
		log.Printf("INFO: documentdb realtime refused for %s: no room for the document watcher (free %dm, %d bytes)",
			inst.ProjectID, capacity.FreeCPUMilli(), capacity.FreeMemBytes())
		return errNotEnoughCapacity
	}
	return nil
}

// documentWatcherAlreadyPlaced says a set-up project's watcher already has its
// room, so running the set-up again is not refused on a full cluster.
func (s *ProvisioningService) documentWatcherAlreadyPlaced(ctx context.Context, inst *domain.DatabaseInstance) bool {
	primary, err := s.currentPrimary(ctx, inst)
	if err != nil {
		return false
	}
	setUp, err := s.documentDBRealtimeSetUp(ctx, inst.Namespace, primary)
	return err == nil && setUp
}

// documentWatcherImageChecker is either platform's check for a pinned
// document watcher image.
type documentWatcherImageChecker interface {
	DocumentWatcherImageSet() error
}

func (s *ProvisioningService) documentWatcherImageSet() error {
	prov, ok := s.factory.Get(domain.PostgreSQL)
	if !ok {
		return nil
	}
	checker, ok := prov.(documentWatcherImageChecker)
	if !ok {
		return nil
	}
	return checker.DocumentWatcherImageSet()
}
