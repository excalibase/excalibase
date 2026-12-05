package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// Blocked addresses (EXC-923). An administrator bans a client address at one
// database's public port; every public Service of the project (Postgres,
// MySQL, the DocumentDB gateway) then carries the bans as the deny list of
// loadBalancerSourceRanges, which Cilium reads as one because of an
// annotation. Like the allow-list, a change is recorded only after the
// Services are read back carrying it.

const (
	banClaimFailure = "claim project for %s: %w"
	banBusyFormat   = "%w (%s)"
)

// ErrDBGuardOff is a call while the dbguard flag is off.
var ErrDBGuardOff = errors.New("blocked addresses are not enabled on this platform")

// ErrDBBanNotFound is a lift of an address that is not blocked.
var ErrDBBanNotFound = errors.New("that address is not blocked")

// ErrDBBanNotObserved is a Service read back without the bans asked for.
var ErrDBBanNotObserved = errors.New("the blocked addresses were not confirmed on the database endpoint; retry to continue")

// ErrDBBanDatapath refuses to render a deny list where it would be read as an
// allow list, which admits only the banned addresses.
var ErrDBBanDatapath = errors.New("blocked addresses need a Cilium datapath (DB_EDGE_DATAPATH=cilium); any other would admit only the blocked addresses")

// DBBansView is a project's blocked addresses as a caller sees them.
type DBBansView struct {
	ProjectID     string
	Bans          []domain.DBEndpointBan
	Mode          domain.DBBanMode
	Max           int
	PublicEnabled bool
	SingleHost    bool
}

// UseBans wires blocked addresses after construction. datapath is
// DB_EDGE_DATAPATH; only "cilium" lets a deny list be rendered.
func (s *DBEndpointService) UseBans(bans storage.DBBanStore, flags features.Flags, datapath string) {
	s.bans, s.flags, s.datapath = bans, flags, datapath
}

func (s *DBEndpointService) guardOn(ctx context.Context) bool {
	return s.bans != nil && features.Enabled(ctx, s.flags, features.DBGuard)
}

// policyWithBans is how the Services render for a list and the bans in force.
// A listed project's bans are kept and not rendered: its owner's list wins.
func (s *DBEndpointService) policyWithBans(ctx context.Context, list domain.DBSourceAllowList, active []domain.DBEndpointBan) (sourcePolicy, error) {
	ranges, _ := domain.DBBanRendering(list.Access, active)
	if len(ranges) == 0 {
		return s.allowListPolicy(ctx, list), nil
	}
	if s.datapath != config.DBEdgeDatapathCilium {
		return sourcePolicy{}, ErrDBBanDatapath
	}
	return sourcePolicy{enforced: true, ranges: ranges, noNodePorts: true, deny: true}, nil
}

func (s *DBEndpointService) forgetBans(ctx context.Context, projectID string) error {
	if s.bans == nil {
		return nil
	}
	return s.bans.DeleteDBBans(ctx, projectID)
}

// claimBans takes the project lease so a change cannot render bans read
// before a concurrent change records.
func (s *DBEndpointService) claimBans(ctx context.Context, projectID string) (func(), error) {
	release, claimed, err := s.claimer.Claim(ctx, projectID, OperationBanChange)
	if err != nil {
		return nil, fmt.Errorf(banClaimFailure, OperationBanChange, err)
	}
	if !claimed {
		return nil, fmt.Errorf(banBusyFormat, ErrProjectOperationRunning, projectID)
	}
	return release, nil
}

// Bans reports the project's blocked addresses.
func (s *DBEndpointService) Bans(ctx context.Context, projectID string) (DBBansView, error) {
	if !s.guardOn(ctx) {
		return DBBansView{}, ErrDBGuardOff
	}
	if _, err := s.project(projectID); err != nil {
		return DBBansView{}, err
	}
	return s.bansView(ctx, projectID)
}

func (s *DBEndpointService) bansView(ctx context.Context, projectID string) (DBBansView, error) {
	list, err := s.storedAllowList(ctx, projectID)
	if err != nil {
		return DBBansView{}, err
	}
	active, err := s.bans.ListDBBans(ctx, projectID, s.now())
	if err != nil {
		return DBBansView{}, err
	}
	endpoint, err := s.endpoints.GetDatabaseEndpoint(ctx, projectID)
	if err != nil {
		return DBBansView{}, err
	}
	_, mode := domain.DBBanRendering(list.Access, active)
	return DBBansView{
		ProjectID: projectID, Bans: domain.ActiveDBBans(active, s.now()), Mode: mode,
		Max: domain.MaxActiveDBBans, PublicEnabled: endpoint.PublicEnabled,
	}, nil
}

// AddBan blocks an address. A servable public project has its Services
// re-rendered and read back first; any other records it for its next Publish.
func (s *DBEndpointService) AddBan(ctx context.Context, projectID string, ban domain.DBEndpointBan) (DBBansView, error) {
	if !s.guardOn(ctx) {
		return DBBansView{}, ErrDBGuardOff
	}
	if s.datapath != config.DBEdgeDatapathCilium {
		return DBBansView{}, ErrDBBanDatapath
	}
	if err := s.orgGuard.CheckProject(ctx, projectID); err != nil {
		return DBBansView{}, err
	}
	release, err := s.claimBans(ctx, projectID)
	if err != nil {
		return DBBansView{}, err
	}
	defer release()
	inst, err := s.project(projectID)
	if err != nil {
		return DBBansView{}, err
	}
	list, err := s.storedAllowList(ctx, projectID)
	if err != nil {
		return DBBansView{}, err
	}
	active, err := s.bans.ListDBBans(ctx, projectID, s.now())
	if err != nil {
		return DBBansView{}, err
	}
	evict, err := domain.DBBanRoom(active, ban.CIDR)
	if err != nil {
		return DBBansView{}, err
	}
	next := append(withoutBan(active, ban.CIDR, evict), ban)
	if err := s.renderBans(ctx, inst, list, next); err != nil {
		return DBBansView{}, err
	}
	if err := s.recordBan(ctx, ban, evict); err != nil {
		return DBBansView{}, s.restoreServices(ctx, inst, err)
	}
	return s.bansView(ctx, projectID)
}

func (s *DBEndpointService) recordBan(ctx context.Context, ban domain.DBEndpointBan, evict string) error {
	if evict != "" {
		if _, err := s.bans.DeleteDBBan(ctx, ban.ProjectID, evict); err != nil {
			return err
		}
	}
	_, err := s.bans.SaveDBBan(ctx, ban)
	return err
}

// RemoveBan lifts a ban by its canonical address.
func (s *DBEndpointService) RemoveBan(ctx context.Context, projectID, cidr string) (DBBansView, error) {
	if !s.guardOn(ctx) {
		return DBBansView{}, ErrDBGuardOff
	}
	if err := s.orgGuard.CheckProject(ctx, projectID); err != nil {
		return DBBansView{}, err
	}
	release, err := s.claimBans(ctx, projectID)
	if err != nil {
		return DBBansView{}, err
	}
	defer release()
	inst, err := s.project(projectID)
	if err != nil {
		return DBBansView{}, err
	}
	list, err := s.storedAllowList(ctx, projectID)
	if err != nil {
		return DBBansView{}, err
	}
	active, err := s.bans.ListDBBans(ctx, projectID, s.now())
	if err != nil {
		return DBBansView{}, err
	}
	if !slices.ContainsFunc(active, func(ban domain.DBEndpointBan) bool { return ban.CIDR == cidr }) {
		return DBBansView{}, ErrDBBanNotFound
	}
	if err := s.renderBans(ctx, inst, list, withoutBan(active, cidr, "")); err != nil {
		return DBBansView{}, err
	}
	if _, err := s.bans.DeleteDBBan(ctx, projectID, cidr); err != nil {
		return DBBansView{}, s.restoreServices(ctx, inst, err)
	}
	return s.bansView(ctx, projectID)
}

// renderBans puts the Services in the state the given bans ask for, and puts
// the recorded state back if they did not take it.
func (s *DBEndpointService) renderBans(ctx context.Context, inst *domain.DatabaseInstance, list domain.DBSourceAllowList, bans []domain.DBEndpointBan) error {
	policy, err := s.policyWithBans(ctx, list, bans)
	if err != nil {
		return err
	}
	if err := s.applyToServices(ctx, inst, policy); err != nil {
		if errors.Is(err, ErrDBAllowListNotObserved) {
			err = ErrDBBanNotObserved
		}
		return s.restoreServices(ctx, inst, err)
	}
	return nil
}

// withoutBan is the bans minus the given addresses, as a new slice.
func withoutBan(bans []domain.DBEndpointBan, cidrs ...string) []domain.DBEndpointBan {
	return slices.DeleteFunc(slices.Clone(bans), func(ban domain.DBEndpointBan) bool { return slices.Contains(cidrs, ban.CIDR) })
}

// SweepExpiredBans re-renders the Services of every project holding a lapsed
// ban, then drops the rows. Rendering reads only bans still in force, so a row
// that outlives a failed sweep is retried and never rendered.
func (s *DBEndpointService) SweepExpiredBans(ctx context.Context) error {
	// Not gated on the flag: a deny list rendered while it was on must still
	// clear when its bans lapse after the flag is turned off.
	if s.bans == nil {
		return nil
	}
	now := s.now()
	projects, err := s.bans.ProjectsWithExpiredDBBans(ctx, now)
	if err != nil {
		return err
	}
	var failures []error
	for _, projectID := range projects {
		if err := s.sweepProject(ctx, projectID, now); err != nil {
			failures = append(failures, fmt.Errorf("blocked addresses of %s: %w", projectID, err))
		}
	}
	return errors.Join(failures...)
}

func (s *DBEndpointService) sweepProject(ctx context.Context, projectID string, now time.Time) error {
	release, claimed, err := s.claimer.Claim(ctx, projectID, OperationBanChange)
	if err != nil {
		return err
	}
	if !claimed {
		log.Printf("blocked addresses of %q: busy with another operation, sweeping next time", projectID)
		return nil
	}
	defer release()
	inst, err := s.instances.FindByProjectID(projectID)
	if err != nil {
		return err
	}
	if inst != nil && inst.DeploymentMode == domain.ModeK8s {
		list, err := s.storedAllowList(ctx, projectID)
		if err != nil {
			return err
		}
		policy, err := s.policyForList(ctx, list, now)
		if err != nil {
			return err
		}
		if err := s.applyToServices(ctx, inst, policy); err != nil {
			return err
		}
	}
	_, err = s.bans.DeleteExpiredDBBans(ctx, projectID, now)
	return err
}

// StartBanSweeper sweeps at once and then every interval while this replica
// leads, so a ban lifts within an interval of its expiry. It returns its stop.
func (s *DBEndpointService) StartBanSweeper(ctx context.Context, leader LeaderChecker, every time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			s.sweepBansIfLeader(ctx, leader)
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return cancel
}

func (s *DBEndpointService) sweepBansIfLeader(ctx context.Context, leader LeaderChecker) {
	leading, err := leader.IsLeader(ctx)
	if err != nil {
		log.Printf("blocked address sweep: leadership check: %v", err)
		return
	}
	if !leading {
		return
	}
	if err := s.SweepExpiredBans(ctx); err != nil {
		log.Printf("blocked address sweep: %v", err)
	}
}
