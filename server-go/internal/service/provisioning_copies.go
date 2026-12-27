package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

var (
	// ErrCopiesNotEnabled refuses a copies request while per-database copies are off.
	ErrCopiesNotEnabled = errors.New("choosing the number of copies is not enabled on this platform")
	// ErrInvalidCopies refuses a copy count the engine does not run.
	ErrInvalidCopies = errors.New("the number of copies is not one the database engine runs")
	// ErrCopiesAbovePlan refuses more copies than the plan allows one database.
	ErrCopiesAbovePlan = errors.New("the plan does not allow that many copies of one database")
	// ErrWritePauseNotAccepted refuses growing a MySQL database until the caller has agreed to the
	// write pause and to the one-way change.
	ErrWritePauseNotAccepted = errors.New("Growing a MySQL database pauses writes for about 15 seconds, sometimes longer, when its primary is switched. Until the new copies are full, new rows may be on one disk only. If the primary restarts while they fill, writes stop until they are full, which takes longer the more data there is. Copies cannot be removed afterwards. Repeat the request with acceptWritePause set to true to accept this.")
	// ErrCopiesNotReady refuses a MySQL password change while the primary cannot commit because copies are being added.
	ErrCopiesNotReady = provisioner.ErrCopiesNotReady
	// ErrCopiesSingleHost refuses more than one copy on a single Docker or Podman host (ADR 0038).
	ErrCopiesSingleHost = errors.New("a single host runs one copy of each database; more copies need a Kubernetes cluster with a node per copy")
)

// PerDatabaseCopies is perDatabaseCopies for the copies reconcile, which asks the same question.
func (s *ProvisioningService) PerDatabaseCopies(ctx context.Context) bool {
	return s.perDatabaseCopies(ctx)
}

// Claim is the project lease user operations hold, looked up at call time so a
// claimer wired after startup is the one used.
func (s *ProvisioningService) Claim(ctx context.Context, projectID string, op ProjectOperation) (func(), bool, error) {
	return s.claimer().Claim(ctx, projectID, op)
}

// perDatabaseCopies reports whether a database's copies are its own choice:
// with high availability on, or while the plan budget charges each copy in full
// and so cannot take the plan's copy count for granted (EXC-901). The flag alone
// is not enough: a self-hosted install with it set charges nothing.
func (s *ProvisioningService) perDatabaseCopies(ctx context.Context) bool {
	return true
}

// sizeByCopies fixes how many copies a new database runs, from the request when
// per-database copies are on (one when it names none) and from the plan when
// they are off, and returns the plan sized to that count. Every refusal comes
// before anything is created.
func (s *ProvisioningService) sizeByCopies(ctx context.Context, req *domain.ProvisioningRequest, plan config.TierConfig) (config.TierConfig, error) {
	if !s.perDatabaseCopies(ctx) {
		if req.Copies != nil {
			return plan, ErrCopiesNotEnabled
		}
		return plan, nil
	}
	copies := 1
	if req.Copies != nil {
		copies = *req.Copies
	}
	if !domain.ValidCopies(req.DBType, copies) {
		return plan, fmt.Errorf(wrappedPair, ErrInvalidCopies, domain.CopiesError(req.DBType, copies))
	}
	if copies > plan.MaxCopies {
		return plan, fmt.Errorf("%w: the plan allows %d", ErrCopiesAbovePlan, plan.MaxCopies)
	}
	if copies > 1 && s.deploymentMode() == domain.ModeDocker {
		return plan, fmt.Errorf("%w (%d copies asked for)", ErrCopiesSingleHost, copies)
	}
	return plan.WithCopies(copies), nil
}

// restoreCopies sizes a restored or copied database by the copies its source
// runs, capped at what the plan allows now and at one on a single host, when
// copies are a database's own choice; otherwise the plan decides as it did
// (EXC-952).
func (s *ProvisioningService) restoreCopies(ctx context.Context, source *domain.DatabaseInstance, plan config.TierConfig) (config.TierConfig, error) {
	if !s.perDatabaseCopies(ctx) {
		return plan, nil
	}
	copies, err := s.copiesOf(ctx, source)
	if errors.Is(err, ErrCopiesUnknown) {
		// A source being created or restored has no count to keep: the copy starts with one.
		copies, err = 1, nil
	}
	if err != nil {
		return plan, err
	}
	copies = min(copies, plan.MaxCopies)
	if s.deploymentMode() == domain.ModeDocker || source.DeploymentMode == domain.ModeDocker {
		copies = 1
	}
	return plan.WithCopies(max(copies, 1)), nil
}

// CopiesOption adjusts a copies change.
type CopiesOption func(*copiesChoices)

type copiesChoices struct{ acceptWritePause bool }

// AcceptWritePause records the caller's yes to the write pause of growing a MySQL database.
func AcceptWritePause(choices *copiesChoices) { choices.acceptWritePause = true }

func newCopiesChoices(options []CopiesOption) copiesChoices {
	var choices copiesChoices
	for _, option := range options {
		option(&choices)
	}
	return choices
}

// budgetCharges reports whether the plan budget is on and admits steps now.
func (s *ProvisioningService) budgetCharges(ctx context.Context) bool {
	return features.Enabled(ctx, s.flags, features.PlanBudget) && s.reserver != nil && s.reserver.BudgetActive(ctx)
}
