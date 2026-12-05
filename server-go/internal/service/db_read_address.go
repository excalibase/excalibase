package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// DBReadAddressService is a project's read-only address (EXC-666): CNPG's
// -ro Service or MOCO's replica Service, inside the cluster and, when an
// Admin opts in, on a public port of its own beside the primary one. New
// connections reach only hot standbys or super_read_only replicas; a session
// held across a failover is not re-routed. A database with one copy has none. It wraps the endpoint
// service so the lifecycle and the primary port's close take it along.
type DBReadAddressService struct {
	inner *DBEndpointService
	store storage.DatabaseReadAddressStore
	flags features.Flags
	// readers says whether a project has the SELECT-only login (EXC-675).
	readers ReaderLogins
	// closeRetry and closeWait bound how long a close waits for a racing
	// enable to finish before giving up.
	closeRetry time.Duration
	closeWait  time.Duration
}

// OperationReadAddress holds the project lease while the read port changes.
const OperationReadAddress ProjectOperation = "read address change"

var (
	// ErrReadAddressNotFollowed: the copies changed and are recorded, but the read address could not follow; the same change sent again retries it.
	ErrReadAddressNotFollowed = errors.New("the database's copies changed but its read address did not follow; send the same change again to retry")
	// ErrReadAddressNoReplica refuses a read address on a database with one copy.
	ErrReadAddressNoReplica = errors.New("a read address needs at least one replica; this database runs one copy")
	// ErrReadAddressNeedsPublicPort refuses a public read port while the primary one is closed.
	ErrReadAddressNeedsPublicPort = errors.New("open the database's public port before its read port")
	// ErrReadAddressCopiesUnreadable is returned when the cluster's copies could not be read.
	ErrReadAddressCopiesUnreadable = errors.New("the database's copies could not be read; retry shortly")
)

var _ PublicEndpointReconciler = (*DBReadAddressService)(nil)
var _ CopiesFollower = (*DBReadAddressService)(nil)

// ReaderLogins reports whether a project has a SELECT-only login on file.
type ReaderLogins interface {
	HasReaderLogin(projectID string) (bool, error)
}

// UseReaderLogins lets the read address name the SELECT-only login.
func (r *DBReadAddressService) UseReaderLogins(readers ReaderLogins) {
	r.readers = readers
}

func NewDBReadAddressService(inner *DBEndpointService, store storage.DatabaseReadAddressStore, flags features.Flags) *DBReadAddressService {
	r := &DBReadAddressService{inner: inner, store: store, flags: flags,
		closeRetry: 500 * time.Millisecond, closeWait: 30 * time.Second}
	inner.extraSpecs = r.publicReaderSpecs
	return r
}

// publicReaderSpecs is the read Service while it is public and offered, so a change to the
// project's allow-list or bans reaches it as it reaches the primary port.
func (r *DBReadAddressService) publicReaderSpecs(ctx context.Context, inst *domain.DatabaseInstance) ([]k8s.PublicDBServiceSpec, error) {
	if !features.Enabled(ctx, r.flags, features.DBReadAddress) {
		return nil, nil
	}
	reader, _, err := r.rows(ctx, inst.ProjectID)
	if err != nil || !reader.IsPublic() {
		return nil, err
	}
	// With no replica the read Service stays down: a publish or an allow-list change must not recreate it.
	replicas, err := r.replicas(ctx, inst)
	if err != nil || replicas == 0 {
		return nil, err
	}
	return []k8s.PublicDBServiceSpec{r.readerSpec(inst, reader.Port)}, nil
}

// DBReadAddressInternal is the in-cluster read address an app beside the database uses.
type DBReadAddressInternal struct {
	Host             string
	Port             int
	ConnectionString string
}

// DBReadAddressView is the project's read address as it stands. Replicas is
// observed from the cluster; Reason says why there is no read address.
type DBReadAddressView struct {
	ProjectID     string
	Engine        string
	Replicas      int
	Reason        string
	SingleHost    bool
	Internal      DBReadAddressInternal
	PublicOffered bool
	PublicOpen    bool
	Enabled       bool
	Available     bool
	Host          string
	Port          int
	// ConnectionString names the user and leaves the password out, like the
	// primary address's strings on this Developer-level surface.
	ConnectionString string
	// Username signs in at the read address; ReadOnlyLogin says it is the
	// SELECT-only login rather than the owner (EXC-675).
	Username      string
	ReadOnlyLogin bool
}

// Describe, SetRequireTLS: the primary endpoint, unchanged.
func (r *DBReadAddressService) Describe(ctx context.Context, projectID string) (DBEndpointView, error) {
	return r.inner.Describe(ctx, projectID)
}

func (r *DBReadAddressService) SetRequireTLS(ctx context.Context, projectID string, requireTLS bool) (DBEndpointView, error) {
	return r.inner.SetRequireTLS(ctx, projectID, requireTLS)
}

// SetPublic closing the primary port closes the read port before and after:
// an enable racing the close cannot leave a read port open on its own.
func (r *DBReadAddressService) SetPublic(ctx context.Context, projectID string, public bool) (DBEndpointView, error) {
	if public || !r.inner.publicOffered() {
		return r.inner.SetPublic(ctx, projectID, public)
	}
	inst, err := r.inner.project(projectID)
	if err != nil {
		return DBEndpointView{}, err
	}
	if err := r.closeReaderLeased(ctx, inst); err != nil {
		return DBEndpointView{}, err
	}
	view, err := r.inner.SetPublic(ctx, projectID, false)
	if err != nil {
		return DBEndpointView{}, err
	}
	if err := r.closeReaderLeased(ctx, inst); err != nil {
		return DBEndpointView{}, err
	}
	return view, nil
}

// Withdraw takes the read Service down before the primary ones; its port is kept.
func (r *DBReadAddressService) Withdraw(ctx context.Context, inst *domain.DatabaseInstance) error {
	if !r.inner.inert(inst) {
		if err := r.withdrawReader(ctx, inst); err != nil {
			return err
		}
	}
	return r.inner.Withdraw(ctx, inst)
}

// Publish brings the read Service back after the primary ones, on the port it held.
func (r *DBReadAddressService) Publish(ctx context.Context, inst *domain.DatabaseInstance) error {
	if err := r.inner.Publish(ctx, inst); err != nil {
		return err
	}
	if r.inner.inert(inst) {
		return nil
	}
	return r.republishReader(ctx, inst)
}

// FollowCopies keeps the read Service in step with a copies change (EXC-954):
// with no replica left it comes down but its port and the Admin's choice stay;
// once replicas return it comes back on the same port. Nothing is opened that
// was not enabled.
func (r *DBReadAddressService) FollowCopies(ctx context.Context, inst *domain.DatabaseInstance, copies int) error {
	if r.inner.inert(inst) {
		return nil
	}
	if domain.ReplicasOf(int64(copies)) == 0 {
		return r.withdrawReader(ctx, inst)
	}
	return r.republishReader(ctx, inst)
}

// republishReader puts back the read Service of a project whose read port is open.
func (r *DBReadAddressService) republishReader(ctx context.Context, inst *domain.DatabaseInstance) error {
	if !features.Enabled(ctx, r.flags, features.DBReadAddress) {
		// A read port left from before a flag rollback is released, not republished.
		return r.closeReader(ctx, inst)
	}
	reader, primary, err := r.rows(ctx, inst.ProjectID)
	if err != nil || !reader.IsPublic() || !primary.IsPublic() {
		return err
	}
	// A resume or an unsuspend must not bring up a read Service with nothing behind it.
	replicas, err := r.replicas(ctx, inst)
	if err != nil || replicas == 0 {
		return err
	}
	return r.inner.publishUnderPolicy(ctx, inst, r.readerSpec(inst, reader.Port))
}

// Release takes the read Service and port down before the primary teardown.
func (r *DBReadAddressService) Release(ctx context.Context, inst *domain.DatabaseInstance) error {
	if !r.inner.inert(inst) {
		if err := r.closeReader(ctx, inst); err != nil {
			return err
		}
	}
	return r.inner.Release(ctx, inst)
}

// ReadAddress reports the project's read address.
func (r *DBReadAddressService) ReadAddress(ctx context.Context, projectID string) (DBReadAddressView, error) {
	inst, err := r.inner.project(projectID)
	if err != nil {
		return DBReadAddressView{}, err
	}
	return r.view(ctx, inst)
}

// SetReadAddress opens or closes the project's public read port. Opening
// needs an active project with a replica and its public port open, and is
// recorded only once the Service is observed.
func (r *DBReadAddressService) SetReadAddress(ctx context.Context, projectID string, enabled bool) (DBReadAddressView, error) {
	if !r.inner.publicOffered() || r.store == nil {
		return DBReadAddressView{}, ErrDBEndpointNotConfigured
	}
	release, claimed, err := r.inner.claimer.Claim(ctx, projectID, OperationReadAddress)
	if err != nil {
		return DBReadAddressView{}, fmt.Errorf("claim project for %s: %w", OperationReadAddress, err)
	}
	if !claimed {
		return DBReadAddressView{}, fmt.Errorf("%w (%s)", ErrProjectOperationRunning, projectID)
	}
	defer release()

	inst, err := r.inner.project(projectID)
	if err != nil {
		return DBReadAddressView{}, err
	}
	if !enabled {
		if err := r.closeReader(ctx, inst); err != nil {
			return DBReadAddressView{}, err
		}
		return r.view(ctx, inst)
	}
	if err := r.inner.orgGuard.CheckProject(ctx, projectID); err != nil {
		return DBReadAddressView{}, err
	}
	if err := r.open(ctx, inst); err != nil {
		return DBReadAddressView{}, err
	}
	return r.view(ctx, inst)
}

func (r *DBReadAddressService) open(ctx context.Context, inst *domain.DatabaseInstance) error {
	if inst.Status != string(domain.StatusActive) {
		return fmt.Errorf("project %s is %s; %w", inst.ProjectID, inst.Status, ErrProjectNotActive)
	}
	replicas, err := r.replicas(ctx, inst)
	if err != nil {
		return err
	}
	if replicas == 0 {
		return ErrReadAddressNoReplica
	}
	if err := r.requirePublicPort(ctx, inst); err != nil {
		return err
	}
	reader, err := r.inner.endpoints.AllocateDatabaseEndpointPort(
		ctx, inst.ProjectID, domain.DBEndpointRoleReader, r.inner.ports, r.inner.quarantine)
	if err != nil {
		return err
	}
	if err := r.inner.publishUnderPolicy(ctx, inst, r.readerSpec(inst, reader.Port)); err != nil {
		return err
	}
	// The primary port may have closed meanwhile; never leave a read port open on its own.
	if err := r.requirePublicPort(ctx, inst); err != nil {
		return errors.Join(err, r.closeReader(ctx, inst))
	}
	if _, err := r.store.SetDatabaseEndpointRolePublic(ctx, inst.ProjectID, domain.DBEndpointRoleReader, true); err != nil {
		return errors.Join(err, r.deleteReaderService(ctx, inst))
	}
	return nil
}

// requirePublicPort refuses a read port unless the primary one is open and answering.
func (r *DBReadAddressService) requirePublicPort(ctx context.Context, inst *domain.DatabaseInstance) error {
	primary, err := r.inner.endpoints.GetDatabaseEndpoint(ctx, inst.ProjectID)
	if err != nil {
		return err
	}
	if !primary.IsPublic() {
		return ErrReadAddressNeedsPublicPort
	}
	exists, err := r.inner.kube.PublicDBServiceExists(ctx, inst.Namespace, publicServiceName(inst))
	if err != nil {
		return fmt.Errorf("confirm database endpoint: %w", err)
	}
	if !exists {
		return ErrReadAddressNeedsPublicPort
	}
	return nil
}

// closeReaderLeased closes the read port under the project lease, waiting a
// bounded time for an enable that holds it.
func (r *DBReadAddressService) closeReaderLeased(ctx context.Context, inst *domain.DatabaseInstance) error {
	held, err := r.holdsReader(ctx, inst.ProjectID)
	if err != nil || !held {
		return err
	}
	deadline := time.Now().Add(r.closeWait)
	for {
		release, claimed, err := r.inner.claimer.Claim(ctx, inst.ProjectID, OperationReadAddress)
		if err != nil {
			return fmt.Errorf("claim project for %s: %w", OperationReadAddress, err)
		}
		if claimed {
			defer release()
			return r.closeReader(ctx, inst)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%w (%s)", ErrProjectOperationRunning, inst.ProjectID)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(r.closeRetry):
		}
	}
}

// closeReader withdraws the read Service and quarantines its port. A project
// that never held one costs one row read and no Kubernetes call.
func (r *DBReadAddressService) closeReader(ctx context.Context, inst *domain.DatabaseInstance) error {
	held, err := r.holdsReader(ctx, inst.ProjectID)
	if err != nil || !held {
		return err
	}
	if err := r.deleteReaderService(ctx, inst); err != nil {
		return err
	}
	return r.inner.endpoints.ReleaseDatabaseEndpointPort(ctx, inst.ProjectID, domain.DBEndpointRoleReader, time.Now())
}

// withdrawReader removes the read Service and keeps its port, for a pause.
func (r *DBReadAddressService) withdrawReader(ctx context.Context, inst *domain.DatabaseInstance) error {
	held, err := r.holdsReader(ctx, inst.ProjectID)
	if err != nil || !held {
		return err
	}
	return r.deleteReaderService(ctx, inst)
}

// holdsReader reports whether the project holds a read port or a record of one.
func (r *DBReadAddressService) holdsReader(ctx context.Context, projectID string) (bool, error) {
	reader, err := r.inner.endpoints.GetDatabaseEndpointForRole(ctx, projectID, domain.DBEndpointRoleReader)
	if err != nil {
		return false, err
	}
	return reader.Port > 0 || reader.PublicEnabled, nil
}

func (r *DBReadAddressService) deleteReaderService(ctx context.Context, inst *domain.DatabaseInstance) error {
	name := domain.DBReadAddressServiceName(inst.Infra, inst.DBType)
	for _, service := range []string{name, name + ipv6ServiceSuffix} {
		if err := r.inner.kube.DeletePublicDBService(ctx, inst.Namespace, service); err != nil {
			return fmt.Errorf("withdraw database read address: %w", err)
		}
		if err := r.inner.awaitServiceGone(ctx, inst.Namespace, service); err != nil {
			return err
		}
	}
	return nil
}

// readerSpec fronts the operator's replica Service: its selector, copied,
// picks replicas only and follows a switchover.
func (r *DBReadAddressService) readerSpec(inst *domain.DatabaseInstance, port int) k8s.PublicDBServiceSpec {
	spec := k8s.PublicDBServiceSpec{
		Name:             domain.DBReadAddressServiceName(inst.Infra, inst.DBType),
		Port:             port,
		ReadWriteService: inst.Infra.PostgresService("ro"),
		SharedIPKey:      r.inner.sharedIPKey,
		ProjectID:        inst.ProjectID,
	}
	if inst.DBType == domain.MySQL {
		spec.ReadWriteService = "moco-" + k8s.MySQLClusterName(inst.Infra) + "-replica"
		spec.TargetPort, spec.PortName = mysqlPort, "mysql"
	}
	return spec
}

// replicas is the cluster's copies beside the primary, read from the cluster
// itself: a plan change moves it, the tier does not say.
func (r *DBReadAddressService) replicas(ctx context.Context, inst *domain.DatabaseInstance) (int, error) {
	gvr, name, field := k8s.CNPGClusterGVR, inst.Infra.PostgresCluster(), "instances"
	if inst.DBType == domain.MySQL {
		gvr, name, field = k8s.MOCOClusterGVR, k8s.MySQLClusterName(inst.Infra), mocoReplicasField
	}
	cluster, err := r.inner.kube.GetCRD(ctx, gvr, inst.Namespace, name)
	if apierrors.IsNotFound(err) {
		return 0, nil
	}
	if err != nil || cluster == nil {
		return 0, fmt.Errorf("%w: %v", ErrReadAddressCopiesUnreadable, err)
	}
	copies, _, err := unstructured.NestedInt64(cluster.Object, "spec", field)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", ErrReadAddressCopiesUnreadable, err)
	}
	return domain.ReplicasOf(copies), nil
}

func (r *DBReadAddressService) rows(ctx context.Context, projectID string) (domain.DBEndpoint, domain.DBEndpoint, error) {
	reader, err := r.inner.endpoints.GetDatabaseEndpointForRole(ctx, projectID, domain.DBEndpointRoleReader)
	if err != nil {
		return domain.DBEndpoint{}, domain.DBEndpoint{}, err
	}
	primary, err := r.inner.endpoints.GetDatabaseEndpoint(ctx, projectID)
	return reader, primary, err
}

func (r *DBReadAddressService) view(ctx context.Context, inst *domain.DatabaseInstance) (DBReadAddressView, error) {
	replicas, err := r.replicas(ctx, inst)
	if err != nil {
		return DBReadAddressView{}, err
	}
	reader, primary, err := r.rows(ctx, inst.ProjectID)
	if err != nil {
		return DBReadAddressView{}, err
	}
	readOnly, err := r.readOnlyLogin(ctx, inst.ProjectID)
	if err != nil {
		return DBReadAddressView{}, err
	}
	view := DBReadAddressView{ProjectID: inst.ProjectID, Replicas: replicas, PublicOffered: r.inner.publicOffered(),
		PublicOpen: primary.IsPublic(), Enabled: reader.PublicEnabled, Port: reader.Port,
		Username: inst.Username, ReadOnlyLogin: readOnly}
	if readOnly {
		view.Username = roleReader
	}
	if inst.DBType == domain.MySQL {
		view.Engine = domain.CredentialEngineMySQL
	}
	if replicas == 0 {
		view.Reason = domain.ReadAddressNoReplica
	} else {
		view.Internal = readInternal(inst, primary, view.Username)
	}
	if !view.PublicOffered {
		return view, nil
	}
	if view.Host, err = domain.DBEndpointHost(inst.ProjectID, r.inner.domainSuffix); err != nil {
		return DBReadAddressView{}, err
	}
	if reader.Port > 0 {
		view.ConnectionString = readString(inst, view.Host, reader.Port, primary, view.Username)
	}
	if reader.IsPublic() && replicas > 0 {
		exists, err := r.inner.kube.PublicDBServiceExists(ctx, inst.Namespace, domain.DBReadAddressServiceName(inst.Infra, inst.DBType))
		if err != nil {
			return DBReadAddressView{}, fmt.Errorf("read database read address state: %w", err)
		}
		view.Available = exists
	}
	return view, nil
}

// readOnlyLogin reports whether the read address names the SELECT-only login.
func (r *DBReadAddressService) readOnlyLogin(ctx context.Context, projectID string) (bool, error) {
	if r.readers == nil || !features.Enabled(ctx, r.flags, features.DBReadRole) {
		return false, nil
	}
	filed, err := r.readers.HasReaderLogin(projectID)
	if err != nil {
		return false, fmt.Errorf("read the read-only login: %w", err)
	}
	return filed, nil
}

func readInternal(inst *domain.DatabaseInstance, primary domain.DBEndpoint, username string) DBReadAddressInternal {
	if inst.DBType == domain.MySQL {
		host := k8s.MySQLReplicaHost(inst.Infra, inst.Namespace)
		return DBReadAddressInternal{Host: host, Port: mysqlPort,
			ConnectionString: mysqlEndpointString(host, mysqlPort, username, inst.DatabaseName)}
	}
	host := inst.Infra.PostgresService("ro") + "." + inst.Namespace + ".svc.cluster.local"
	return DBReadAddressInternal{Host: host, Port: postgresPort,
		ConnectionString: domain.DBConnectionString(host, postgresPort, username, inst.DatabaseName, internalSSLMode(primary))}
}

func readString(inst *domain.DatabaseInstance, host string, port int, primary domain.DBEndpoint, username string) string {
	if inst.DBType == domain.MySQL {
		return mysqlEndpointString(host, port, username, inst.DatabaseName)
	}
	return domain.DBConnectionString(host, port, username, inst.DatabaseName, primary.SSLMode())
}
