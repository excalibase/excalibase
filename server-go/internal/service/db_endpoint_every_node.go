package service

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// onEveryNode gives the Service a node port equal to its public port, so every node answers it and
// the database outlives the node holding the shared address. The source ranges guard the node port
// too (Cilium's lbSourceRangeAllTypes), so a listed or banned project keeps its rules. The IPv6
// Service carries the same port and takes no node port: two Services cannot hold one.
func (s *DBEndpointService) onEveryNode(spec k8s.PublicDBServiceSpec) k8s.PublicDBServiceSpec {
	if !s.everyNode || spec.IPv6Address != "" {
		return spec
	}
	spec.NodePort, spec.NoNodePorts = spec.Port, false
	return spec
}

type dbEndpointInstanceLister interface {
	FindAll() ([]*domain.DatabaseInstance, error)
}

// ResyncPublicServices renders every open database's Services again, so projects opened before
// the every-node setting was turned on (or off) follow it without anyone touching them.
func (s *DBEndpointService) ResyncPublicServices(ctx context.Context) error {
	lister, ok := s.instances.(dbEndpointInstanceLister)
	if !ok {
		return fmt.Errorf("resync public databases: %T cannot list projects", s.instances)
	}
	all, err := lister.FindAll()
	if err != nil {
		return fmt.Errorf("resync public databases: %w", err)
	}
	var failures []error
	for _, inst := range all {
		if inst.DeploymentMode != domain.ModeK8s {
			continue
		}
		if err := s.resyncProject(ctx, inst.ProjectID); err != nil {
			failures = append(failures, fmt.Errorf("public database of %s: %w", inst.ProjectID, err))
		}
	}
	return errors.Join(failures...)
}

func (s *DBEndpointService) resyncProject(ctx context.Context, projectID string) error {
	release, claimed, err := s.claimer.Claim(ctx, projectID, OperationBanChange)
	if err != nil {
		return err
	}
	if !claimed {
		return errors.New("busy with another operation")
	}
	defer release()
	// Read again under the claim: it may have been paused or removed since the list.
	inst, err := s.instances.FindByProjectID(projectID)
	if err != nil || inst == nil {
		return err
	}
	if s.orgGuard.CheckProject(ctx, projectID) != nil {
		return nil // a suspended owner's database stays closed
	}
	list, err := s.storedAllowList(ctx, projectID)
	if err != nil {
		return err
	}
	policy, err := s.policyForList(ctx, list, s.now())
	if err != nil {
		return err
	}
	return s.applyToServices(ctx, inst, policy)
}

// StartEveryNodeResync runs the resync on the leading replica until one pass has no failure.
// It returns its stop.
func (s *DBEndpointService) StartEveryNodeResync(ctx context.Context, leader LeaderChecker, retry time.Duration) func() {
	ctx, cancel := context.WithCancel(ctx)
	go func() {
		ticker := time.NewTicker(retry)
		defer ticker.Stop()
		for !s.resyncIfLeader(ctx, leader) {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return cancel
}

func (s *DBEndpointService) resyncIfLeader(ctx context.Context, leader LeaderChecker) bool {
	leading, err := leader.IsLeader(ctx)
	if err != nil {
		log.Printf("public database resync: leadership check: %v", err)
		return false
	}
	if !leading {
		return false
	}
	if err := s.ResyncPublicServices(ctx); err != nil {
		log.Printf("public database resync: %v", err)
		return false
	}
	return true
}

// publishWithPolicy creates one Service carrying the project's access policy and,
// when the policy is enforced, reads it back.
func (s *DBEndpointService) publishWithPolicy(ctx context.Context, inst *domain.DatabaseInstance, spec k8s.PublicDBServiceSpec, policy sourcePolicy) error {
	spec.SourceRanges, spec.NoNodePorts, spec.DenySourceRanges = policy.ranges, policy.noNodePorts, policy.deny
	spec = s.onEveryNode(spec)
	if err := s.ensureServiceObserved(ctx, inst, spec); err != nil {
		return err
	}
	if policy.enforced || s.guardOn(ctx) {
		return s.confirmSourceRanges(ctx, inst.Namespace, spec)
	}
	return nil
}

// publishUnderPolicy is publishWithPolicy with the policy read from the project's stored rules.
func (s *DBEndpointService) publishUnderPolicy(ctx context.Context, inst *domain.DatabaseInstance, spec k8s.PublicDBServiceSpec) error {
	policy, err := s.servicePolicy(ctx, inst.ProjectID)
	if err != nil {
		return err
	}
	if err := s.publishWithPolicy(ctx, inst, spec, policy); err != nil {
		return err
	}
	return s.publishReaderIPv6(ctx, inst, spec, policy)
}
