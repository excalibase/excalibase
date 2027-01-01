package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/orgguard"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A platform admin isolates a database under attack by hand (EXC-921): its
// Services move to the quarantine address and its name gets a record of its
// own pointing there, so the flood is mitigated on an address no other tenant
// shares, and only one database at a time may be there. The port stays, so the connection string does not change. Restore
// is the reverse. Neither reports success until the Service address and the
// DNS record have been read back; a move that cannot be confirmed is put back.

// DBIsolationMode says whether this install can isolate a database at all.
type DBIsolationMode string

const (
	DBIsolationModeCluster  DBIsolationMode = "cluster"
	DBIsolationModeHostOnly DBIsolationMode = "host-only"
)

const (
	projectNotFoundMsg  = "project not found"
	confirmEndpointFail = "confirm database endpoint: %w"
)

var (
	// ErrDBIsolationUnavailable wraps the reason the action cannot run here.
	ErrDBIsolationUnavailable     = errors.New("isolation is unavailable")
	ErrDBIsolationNotPublic       = errors.New("the database has no public port to move")
	ErrDBIsolationNotServable     = errors.New("the database is not running, so it has no Service to move; resume it first")
	ErrDBIsolationProjectNotFound = errors.New(projectNotFoundMsg)
	// ErrDBIsolationNotObserved: the Service or the record did not read back as asked within the wait.
	ErrDBIsolationNotObserved = errors.New("the move was not confirmed and was put back; retry to continue")
	// ErrDBIsolationAddressInUse: the quarantine address holds another database already.
	ErrDBIsolationAddressInUse = errors.New("another database is already isolated on the quarantine address; restore it first")
	// ErrDBIsolationPutBackFailed: the move failed and so did undoing it.
	ErrDBIsolationPutBackFailed = errors.New("the move could not be undone; retry restore")

	errNoIsolationPool = errors.New("no quarantine address is configured (EXCALIBASE_DB_ISOLATION_POOL and EXCALIBASE_DB_ISOLATION_ADDRESS)")
	errNoIsolationDNS  = errors.New("no DNS token is configured (EXCALIBASE_DB_ISOLATION_DNS_TOKEN), so the database's name cannot be pointed at the quarantine address")
	errHostOnly        = errors.New("a single host has one address: block the attacker at the host's firewall instead")
)

// isolationUnavailable keeps the sentinel the handler maps and the reason it shows.
func isolationUnavailable(reason error) error {
	return fmt.Errorf(wrappedPair, ErrDBIsolationUnavailable, reason)
}

// DBHostRecords writes the per-project record (internal/dbdns).
type DBHostRecords interface {
	PointHost(ctx context.Context, host, address string) error
	HostAddress(ctx context.Context, host string) (string, error)
	ClearHost(ctx context.Context, host string) error
	// HostIPv6Address is the name's AAAA (EXC-925): while it has one, the
	// wildcard no longer answers for it, so restore keeps an A of its own.
	HostIPv6Address(ctx context.Context, host string) (string, error)
}

// DBIsolationStatus is what the admin console needs to offer the action.
type DBIsolationStatus struct {
	Mode      DBIsolationMode `json:"mode"`
	Available bool            `json:"available"`
	Reason    string          `json:"reason,omitempty"`
	Isolated  []string        `json:"isolated"`
}

// DBIsolationResult is what was read back after a move.
type DBIsolationResult struct {
	ProjectID      string               `json:"projectId"`
	Host           string               `json:"host"`
	Pool           domain.DBAddressPool `json:"pool"`
	ServiceAddress string               `json:"serviceAddress"`
	DNSAddress     string               `json:"dnsAddress,omitempty"`
}

// DBIsolationAPI is what the admin handler serves, on either kind of install.
type DBIsolationAPI interface {
	Status(ctx context.Context) (DBIsolationStatus, error)
	Isolate(ctx context.Context, projectID string) (DBIsolationResult, error)
	Restore(ctx context.Context, projectID string) (DBIsolationResult, error)
}

// DBIsolationConfig wires the service. Endpoints nil means the install offers
// no public database endpoints; DNS nil means no token was configured.
type DBIsolationConfig struct {
	Endpoints *DBEndpointService
	// Republish re-renders every public Service of a project, read address included.
	Republish PublicEndpointReconciler
	Pools     storage.DBAddressPoolStore
	DNS       DBHostRecords
	Pool      string
	Address   string
}

// DBIsolationService moves a Kubernetes project's database between pools.
type DBIsolationService struct {
	endpoints      *DBEndpointService
	republish      PublicEndpointReconciler
	pools          storage.DBAddressPoolStore
	dns            DBHostRecords
	pool           string
	address        string
	addressTimeout time.Duration
	addressPoll    time.Duration
	moveTimeout    time.Duration
}

var _ DBIsolationAPI = (*DBIsolationService)(nil)

const (
	defaultIsolationAddressTimeout = 30 * time.Second
	defaultIsolationAddressPoll    = 500 * time.Millisecond
	// isolationMoveTimeout bounds one whole move, put-back included, which
	// runs to the end whether or not the admin's request is still there.
	isolationMoveTimeout = 3 * time.Minute
)

func NewDBIsolationService(c DBIsolationConfig) *DBIsolationService {
	return &DBIsolationService{
		endpoints: c.Endpoints, republish: c.Republish, pools: c.Pools, dns: c.DNS,
		pool: c.Pool, address: c.Address,
		addressTimeout: defaultIsolationAddressTimeout, addressPoll: defaultIsolationAddressPoll,
		moveTimeout: isolationMoveTimeout,
	}
}

// Status says whether the action can run and which databases are isolated.
func (s *DBIsolationService) Status(ctx context.Context) (DBIsolationStatus, error) {
	status := DBIsolationStatus{Mode: DBIsolationModeCluster, Isolated: []string{}}
	if s.pools != nil {
		isolated, err := s.pools.ListIsolatedDatabases(ctx)
		if err != nil {
			return DBIsolationStatus{}, err
		}
		status.Isolated = isolated
	}
	if err := s.unavailable(); err != nil {
		status.Reason = err.Error()
		return status, nil
	}
	status.Available = true
	return status, nil
}

// unavailable names the missing piece; nil when everything is configured.
func (s *DBIsolationService) unavailable() error {
	switch {
	case s.endpoints == nil || s.republish == nil || s.pools == nil || !s.endpoints.publicOffered():
		return ErrDBEndpointNotConfigured
	case s.pool == "" || s.address == "":
		return errNoIsolationPool
	case s.dns == nil:
		return errNoIsolationDNS
	default:
		return nil
	}
}

// Isolate moves the project's Services and name to the quarantine address.
func (s *DBIsolationService) Isolate(ctx context.Context, projectID string) (DBIsolationResult, error) {
	return s.move(ctx, projectID, domain.DBAddressPoolQuarantine)
}

// Restore moves them back to the default pool and removes the record.
func (s *DBIsolationService) Restore(ctx context.Context, projectID string) (DBIsolationResult, error) {
	return s.move(ctx, projectID, domain.DBAddressPoolDefault)
}

func (s *DBIsolationService) move(ctx context.Context, projectID string, to domain.DBAddressPool) (DBIsolationResult, error) {
	if err := s.unavailable(); err != nil {
		return DBIsolationResult{}, isolationUnavailable(err)
	}
	release, claimed, err := s.endpoints.claimer.Claim(ctx, projectID, OperationIsolation)
	if err != nil {
		return DBIsolationResult{}, fmt.Errorf(banClaimFailure, OperationIsolation, err)
	}
	if !claimed {
		return DBIsolationResult{}, fmt.Errorf(banBusyFormat, ErrProjectOperationRunning, projectID)
	}
	defer release()
	inst, public, err := s.movable(ctx, projectID, to)
	if err != nil {
		return DBIsolationResult{}, err
	}
	host, err := domain.DBEndpointHost(projectID, s.endpoints.domainSuffix)
	if err != nil {
		return DBIsolationResult{}, err
	}
	from, err := s.pools.GetDatabaseAddressPool(ctx, projectID)
	if err != nil {
		return DBIsolationResult{}, err
	}
	// The move runs to its end, undone if it cannot finish, even when the
	// admin's request goes away half way: a half-moved database is the worst case.
	moveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), s.moveTimeout)
	defer cancel()
	if err := s.pools.SetDatabaseAddressPool(moveCtx, projectID, to); err != nil {
		if errors.Is(err, storage.ErrDBAddressPoolInUse) {
			return DBIsolationResult{}, fmt.Errorf(wrappedPair, ErrDBIsolationAddressInUse, err)
		}
		return DBIsolationResult{}, err
	}
	result, err := s.converge(moveCtx, inst, host, to, public)
	if err != nil {
		if undo := s.putBack(moveCtx, inst, host, from, public); undo != nil {
			return DBIsolationResult{}, errors.Join(fmt.Errorf(wrappedPair, ErrDBIsolationPutBackFailed, undo), err)
		}
		return DBIsolationResult{}, err
	}
	return result, nil
}

// movable loads the project and refuses one with nothing to move. Restore
// also runs for a database whose port was closed while it was isolated.
func (s *DBIsolationService) movable(ctx context.Context, projectID string, to domain.DBAddressPool) (*domain.DatabaseInstance, bool, error) {
	inst, err := s.endpoints.instances.FindByProjectID(projectID)
	if err != nil {
		return nil, false, fmt.Errorf(readProjectFailed, projectID, err)
	}
	if inst == nil || inst.DeploymentMode != domain.ModeK8s {
		return nil, false, ErrDBIsolationProjectNotFound
	}
	endpoint, err := s.endpoints.endpoints.GetDatabaseEndpoint(ctx, projectID)
	if err != nil {
		return nil, false, err
	}
	public := endpoint.IsPublic()
	if !public && to == domain.DBAddressPoolQuarantine {
		return nil, false, ErrDBIsolationNotPublic
	}
	if public && !servableNow(inst.Status) {
		return nil, false, ErrDBIsolationNotServable
	}
	return inst, public, nil
}

// publish re-renders the Services onto the recorded pool and says whether the port is open. A suspended owner's port stays
// closed, which is no failure of the move: the release opens it on the pool recorded by then (EXC-1491).
func (s *DBIsolationService) publish(ctx context.Context, inst *domain.DatabaseInstance) (open bool, err error) {
	err = s.republish.Publish(ctx, inst)
	if errors.Is(err, orgguard.ErrOrgSuspended) {
		return false, s.republish.Withdraw(ctx, inst)
	}
	return err == nil, err
}

// converge re-renders the Services onto the pool, waits for their address,
// then points the name, reading each back.
func (s *DBIsolationService) converge(ctx context.Context, inst *domain.DatabaseInstance, host string, to domain.DBAddressPool, public bool) (DBIsolationResult, error) {
	result := DBIsolationResult{ProjectID: inst.ProjectID, Host: host, Pool: to}
	if public {
		open, err := s.publish(ctx, inst)
		if err != nil {
			return result, err
		}
		public = open
	}
	if public {
		address, err := s.awaitServices(ctx, inst, to)
		if err != nil {
			return result, err
		}
		result.ServiceAddress = address
	}
	address, err := s.pointName(ctx, host, to, result.ServiceAddress)
	result.DNSAddress = address
	return result, err
}

// putBack restores the pool the project was on after a move that could not
// be confirmed; an error means the database is left half moved.
func (s *DBIsolationService) putBack(ctx context.Context, inst *domain.DatabaseInstance, host string, from domain.DBAddressPool, public bool) error {
	if err := s.pools.SetDatabaseAddressPool(ctx, inst.ProjectID, from); err != nil {
		return fmt.Errorf("put the address pool back: %w", err)
	}
	var errs []error
	serviceAddress := ""
	if public {
		open, err := s.publish(ctx, inst)
		errs = append(errs, err)
		public = open || err != nil
	}
	if public && from == domain.DBAddressPoolDefault {
		address, err := s.awaitServices(ctx, inst, from)
		serviceAddress = address
		errs = append(errs, err)
	}
	if _, err := s.pointName(ctx, host, from, serviceAddress); err != nil {
		errs = append(errs, fmt.Errorf("put the DNS record back: %w", err))
	}
	return errors.Join(errs...)
}

// pointName writes the record for the pool and reads it back. serviceAddress
// is what the Services answer on, which a name with an AAAA keeps as its A.
func (s *DBIsolationService) pointName(ctx context.Context, host string, pool domain.DBAddressPool, serviceAddress string) (string, error) {
	want := ""
	if pool == domain.DBAddressPoolQuarantine {
		want = s.address
		if err := s.dns.PointHost(ctx, host, want); err != nil {
			return "", fmt.Errorf("point %s at the quarantine address: %w", host, err)
		}
	} else {
		restored, err := s.restoreName(ctx, host, serviceAddress)
		if err != nil {
			return "", err
		}
		want = restored
	}
	got, err := s.dns.HostAddress(ctx, host)
	if err != nil {
		return "", fmt.Errorf("read back the record of %s: %w", host, err)
	}
	if got != want {
		return got, fmt.Errorf("%w: %s resolves to %q, want %q", ErrDBIsolationNotObserved, host, got, want)
	}
	return got, nil
}

// restoreName sends the name back to the shared address: through the wildcard,
// or, for a name with its own AAAA (EXC-925), through an A record of its own,
// since the wildcard no longer answers for it.
func (s *DBIsolationService) restoreName(ctx context.Context, host, serviceAddress string) (string, error) {
	ipv6, err := s.dns.HostIPv6Address(ctx, host)
	if err != nil {
		return "", fmt.Errorf("read the AAAA record of %s: %w", host, err)
	}
	if ipv6 == "" {
		if err := s.dns.ClearHost(ctx, host); err != nil {
			return "", fmt.Errorf("remove the record of %s: %w", host, err)
		}
		return "", nil
	}
	if serviceAddress == "" {
		return "", fmt.Errorf("%w: %s has an AAAA record but no shared address was read back for its A record", ErrDBIsolationNotObserved, host)
	}
	if err := s.dns.PointHost(ctx, host, serviceAddress); err != nil {
		return "", fmt.Errorf("point %s back at the shared address: %w", host, err)
	}
	return serviceAddress, nil
}
