package provisioner

import (
	"context"
	"errors"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// StageCallback receives provisioning stage updates (legacy callback form).
type StageCallback func(stage domain.ProvisioningStage)

// DatabaseProvisioner defines the strategy interface for database provisioning.
// Implementations may implement RollbackAware to support compensation on failure.
type DatabaseProvisioner interface {
	Provision(ctx context.Context, req domain.ProvisioningRequest, tier config.TierConfig, cb StageCallback) (*ProvisioningResult, error)
	Deprovision(ctx context.Context, namespace, projectID string) error
	GetStatus(ctx context.Context, namespace, projectID string) (*ProvisioningStatus, error)
	ConfigureBackup(ctx context.Context, namespace, projectID, schedule string, retention int) error
	SupportedType() domain.DatabaseType
}

// ImagePreparer is implemented by a provisioner that fetches images itself. The
// fetch runs ahead of the build, whose deadline it must not eat into: a first
// pull takes as long as the network does.
type ImagePreparer interface {
	PrepareImages(ctx context.Context, req domain.ProvisioningRequest) error
}

// Pauser is the optional interface a provisioner implements when it
// supports stop-without-deprovision. K8s/CNPG hibernates the cluster
// (cnpg.io/hibernation annotation); Docker stops the container. Both paths preserve
// data volumes so Resume can spin the workload back up. Adapters
// that lack pause just don't implement this interface and
// the pauseService returns ErrPauseUnsupported.
// clusterName is the database's stored name (InfraNames.ClusterName), never its project id.
type Pauser interface {
	// StopReplication ends the tenant watcher's replication session.
	// CNPG's smart shutdown waits on open replication connections, so a
	// watcher still streaming holds the primary up for minutes (EXC-363).
	StopReplication(ctx context.Context, namespace, clusterName string) error
	// Pause stops the workload and returns only once no database pod is
	// running. A Terminating pod still counts as running: it still holds
	// the CPU request cluster capacity admission plans against.
	Pause(ctx context.Context, namespace, clusterName string) error
	// Resume starts the workload and returns only once the database is
	// serving again.
	Resume(ctx context.Context, namespace, clusterName string) error
	// WorkloadStopped reports whether the project's database is observed
	// not running. A pause that failed after the database went down leaves
	// a row saying PAUSING; only this can tell that apart from a pause that
	// failed before the database went anywhere.
	WorkloadStopped(ctx context.Context, namespace, clusterName string) (bool, error)
}

// RollbackAware is an optional interface a provisioner can implement to
// enable per-stage rollback via ProvisionContext. The service layer will
// prefer ProvisionWithRollback when the provisioner implements this.
type RollbackAware interface {
	ProvisionWithRollback(ctx context.Context, req domain.ProvisioningRequest, tier config.TierConfig, pc *ProvisionContext) (*ProvisioningResult, error)
}

type ProvisioningResult struct {
	Host         string
	ReadOnlyHost string
	Port         int
	DatabaseName string
	Username     string
	Password     string
	SSLMode      string
	Namespace    string
}

type ProvisioningStatus struct {
	Phase   string // Running, Pending, Failed, Asleep
	Ready   bool
	Message string
}

// PhaseAsleep is a database that runs no Postgres on purpose: hibernated, or
// fenced in the serverless warm pool (EXC-994). It is not unhealthy.
const PhaseAsleep = "Asleep"

// PhaseRunning and PhasePending are the other phases a provisioner reports.
const (
	PhaseRunning = "Running"
	PhasePending = "Pending"
)

// ErrClusterFenced refuses to wait on a cluster the warm pool holds fenced:
// only the pool lifts the fence, under the disk's lease (EXC-994).
var ErrClusterFenced = errors.New("the database is asleep in the serverless warm pool; only the pool wakes it")

// Factory selects the appropriate provisioner for a database type.
type Factory struct {
	provisioners map[domain.DatabaseType]DatabaseProvisioner
}

func NewFactory(provisionerList ...DatabaseProvisioner) *Factory {
	m := make(map[domain.DatabaseType]DatabaseProvisioner)
	for _, p := range provisionerList {
		m[p.SupportedType()] = p
	}
	return &Factory{provisioners: m}
}

func (f *Factory) Get(dbType domain.DatabaseType) (DatabaseProvisioner, bool) {
	p, ok := f.provisioners[dbType]
	return p, ok
}

// Registered returns every provisioner in the factory. Used by
// optional-feature wiring (Pauser, RollbackAware) to cherry-pick
// implementations that satisfy the optional interface.
func (f *Factory) Registered() []DatabaseProvisioner {
	out := make([]DatabaseProvisioner, 0, len(f.provisioners))
	for _, p := range f.provisioners {
		out = append(out, p)
	}
	return out
}
