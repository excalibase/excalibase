package service

import (
	"context"
	"errors"
	"fmt"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// OperationServerless holds the project lease while its serverless choice changes (EXC-996).
const OperationServerless ProjectOperation = "serverless change"

var (
	// ErrServerlessUnavailable refuses a serverless choice on a platform that cannot put
	// a database to sleep and wake it: the warm pool and its waker are not running here.
	ErrServerlessUnavailable = errors.New("serverless databases are not available on this platform")
	// ErrServerlessPostgresOnly refuses serverless for any database but plain Postgres.
	ErrServerlessPostgresOnly = errors.New("serverless is available for Postgres databases only")
	// ErrServerlessNotPossible refuses switching a database the pool cannot keep: more than one copy,
	// or a disk two pods could mount (only a database created as serverless can be switched to it).
	ErrServerlessNotPossible = errors.New("this database cannot be made serverless")
	// ErrServerlessOneCopy refuses serverless for a database the pool cannot keep, one with more than one copy.
	ErrServerlessOneCopy = errors.New("serverless needs a database that runs one copy")
)

// ServerlessSwitch is the warm pool's leased switch between always-on and
// serverless; the sleep pass and the waker go through the same leases.
type ServerlessSwitch interface {
	CanSleep(cluster *unstructured.Unstructured, projectID string) error
	Wake(ctx context.Context, cluster *unstructured.Unstructured) error
	SetServerless(ctx context.Context, cluster *unstructured.Unstructured, projectID string, on bool) error
}

// serverlessParts is what a ProvisioningService holds of the serverless choice (EXC-996).
type serverlessParts struct {
	// serverless is the warm pool's switch; nil means serverless is not offered here.
	serverless ServerlessSwitch
	// restartWatchers replaces RestartReplication after a wake; tests set it, nil uses the real one.
	restartWatchers func(context.Context, *domain.DatabaseInstance) error
	// awakeHolder keeps a serverless database awake for an operation (EXC-1164).
	awakeHolder AwakeHolder
}

// sizeDatabase fixes a new database's copies, then whether it is serverless.
func (s *ProvisioningService) sizeDatabase(ctx context.Context, req *domain.ProvisioningRequest, tierType domain.TierType, plan config.TierConfig) (config.TierConfig, error) {
	plan, err := s.sizeByCopies(ctx, req, plan)
	if err != nil {
		return plan, err
	}
	return plan, s.resolveServerless(req, tierType, plan.Instances)
}

// SetServerlessSwitch wires the warm pool's switch. Left unset, serverless is not
// offered: every request for it is refused and no database is made serverless.
func (s *ProvisioningService) SetServerlessSwitch(sw ServerlessSwitch) {
	s.serverless = sw
}

// ServerlessOffered reports whether this platform can sleep and wake databases.
func (s *ProvisioningService) ServerlessOffered() bool {
	return s.serverless != nil
}

// resolveServerless settles whether a new database is serverless. A caller who
// chose it gets it or a refusal. A caller who did not gets the plan's default:
// serverless on Free where it is offered and the database can sleep, always-on
// otherwise, and never a refusal for a default.
func (s *ProvisioningService) resolveServerless(req *domain.ProvisioningRequest, tierType domain.TierType, instances int) error {
	req.Serverless = false
	fits := req.DBType == domain.PostgreSQL && !req.DocumentDB && instances == 1 && s.deploymentMode() == domain.ModeK8s
	if req.ServerlessChoice == nil {
		req.Serverless = tierType == domain.Free && s.ServerlessOffered() && fits
		return nil
	}
	if !*req.ServerlessChoice {
		return nil
	}
	switch {
	case !s.ServerlessOffered():
		return ErrServerlessUnavailable
	case req.DBType != domain.PostgreSQL || req.DocumentDB || s.deploymentMode() != domain.ModeK8s:
		return ErrServerlessPostgresOnly
	case instances != 1:
		return ErrServerlessOneCopy
	}
	req.Serverless = true
	return nil
}

// SetServerless switches a database between serverless and always-on. It goes
// through the pool's lease, the one a sleep and a wake hold, so it never writes
// under a sleep in flight; a database asleep is woken before it is made always-on.
func (s *ProvisioningService) SetServerless(ctx context.Context, projectID string, on bool) error {
	if !s.ServerlessOffered() {
		return ErrServerlessUnavailable
	}
	if err := s.orgGuard.CheckProject(ctx, projectID); err != nil {
		return err
	}
	inst, release, err := s.holdProject(ctx, projectID, OperationServerless, requireActive)
	if err != nil {
		return err
	}
	defer release()
	if err := s.requireKubernetes(inst); err != nil {
		return err
	}
	if inst.DBType != domain.PostgreSQL || inst.DocumentDB {
		return ErrServerlessPostgresOnly
	}
	cluster, err := s.projectCluster(ctx, inst)
	if err != nil {
		return err
	}
	if serverlessOn(cluster) == on {
		return nil
	}
	if on {
		if err := s.serverless.CanSleep(cluster, projectID); err != nil {
			return fmt.Errorf(wrapWithCause, ErrServerlessNotPossible, err)
		}
		return s.serverless.SetServerless(ctx, cluster, projectID, true)
	}
	if err := s.wakeBeforeAlwaysOn(ctx, inst, cluster); err != nil {
		return err
	}
	return s.serverless.SetServerless(ctx, cluster, projectID, false)
}

// wakeBeforeAlwaysOn wakes a database the pool put to sleep and restarts its watchers.
func (s *ProvisioningService) wakeBeforeAlwaysOn(ctx context.Context, inst *domain.DatabaseInstance, cluster *unstructured.Unstructured) error {
	if !k8s.ClusterWarmFenced(cluster) {
		return nil
	}
	if err := s.serverless.Wake(ctx, cluster); err != nil {
		return fmt.Errorf("wake %s before making it always-on: %w", inst.ProjectID, err)
	}
	if err := s.watchersAfterWake()(ctx, inst); err != nil {
		return fmt.Errorf("restart the watchers of %s after the wake: %w", inst.ProjectID, err)
	}
	return nil
}

func serverlessOn(cluster *unstructured.Unstructured) bool {
	return cluster.GetLabels()[k8s.ServerlessLabel] == "true"
}

// serverlessOffered is what Studio shows of one database: serverless is on the
// platform and this database is one the pool can keep.
func (s *ProvisioningService) serverlessOfferedFor(cluster *unstructured.Unstructured, inst *domain.DatabaseInstance) bool {
	return s.ServerlessOffered() && !inst.DocumentDB && s.serverless.CanSleep(cluster, inst.ProjectID) == nil
}

// watchersAfterWake restarts the watchers a wake left stopped: the user's resume does the same.
func (s *ProvisioningService) watchersAfterWake() func(context.Context, *domain.DatabaseInstance) error {
	if s.restartWatchers != nil {
		return s.restartWatchers
	}
	return s.RestartReplication
}
