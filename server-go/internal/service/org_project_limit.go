package service

import (
	"context"
	"errors"
	"github.com/excalibase/provisioning-poc/internal/planbudget"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// OrgProjectLimitError is the single refusal a caller is given when their
// organisation has no free project slot. It names the limit and the customer's
// own projects that hold the slots, with their state, and never the
// organisation id or a project id. Tier is for the caller's code, not its words.
type OrgProjectLimitError struct {
	Limit   int
	Tier    domain.TierType
	Holders []storage.SlotHolder
}

func (e *OrgProjectLimitError) Error() string { return limitSentence(e.Limit, e.Holders) }

// Unwrap lets callers recognise the refusal through the store's sentinel
// without depending on which store answered.
func (e *OrgProjectLimitError) Unwrap() error { return storage.ErrOrgProjectLimitReached }

// RestoreProjectLimitError refuses restoring a project in its deletion grace
// period while every slot of the organisation's plan is in use: the deleted
// project gave its slot up, so getting it back needs a free one. It says what
// every other limit refusal says, and by when.
type RestoreProjectLimitError struct {
	Limit   int
	Holders []storage.SlotHolder
	// DueAt is when the scheduled deletion removes the data: the customer has until then.
	DueAt *time.Time
}

func (e *RestoreProjectLimitError) Error() string {
	sentence := limitSentence(e.Limit, e.Holders)
	if e.DueAt == nil {
		return sentence
	}
	return sentence + ", then cancel the deletion again before " + e.DueAt.UTC().Format("2 January 2006 15:04 UTC")
}

// Unwrap identifies the refusal as the project limit.
func (e *RestoreProjectLimitError) Unwrap() error { return storage.ErrOrgProjectLimitReached }

// ErrProjectStoreUnavailable is returned when the platform database could not
// say whether the organisation has room. The request fails: an unanswered
// count is never read as free capacity.
var ErrProjectStoreUnavailable = errors.New("the project could not be registered")

// OrgProjectCapacity answers whether an organisation may take one more
// project. *ProvisioningService implements it; the backup service depends on
// this narrow surface so a restore is metered exactly like a provision.
type OrgProjectCapacity interface {
	EnsureOrgCanTakeProject(ctx context.Context, orgID string) error
	// RequireRestoreDiskFits refuses a restore whose source disk the
	// organisation's plan cannot hold (EXC-492).
	RequireRestoreDiskFits(ctx context.Context, source *domain.DatabaseInstance) error
}

// EnsureOrgCanTakeProject is EnsureOrgProjectCapacity at the organisation's
// current plan, plus a node for each of that plan's instances.
func (s *ProvisioningService) EnsureOrgCanTakeProject(ctx context.Context, orgID string) error {
	tier, err := s.orgTier(ctx, orgID)
	if err != nil {
		return err
	}
	if err := s.EnsureOrgProjectCapacity(ctx, orgID, tier); err != nil {
		return err
	}
	return s.RequireNodesForTier(ctx, tier)
}

// EnsureOrgProjectCapacity refuses a new project before anything is created
// when the organisation is already at its tier limit. It is an early answer,
// not the enforcement: the slot is taken atomically at insert time, so two
// callers that pass this check at once still cannot both get the last slot.
func (s *ProvisioningService) EnsureOrgProjectCapacity(ctx context.Context, orgID string, tierType domain.TierType) error {
	limit, err := s.orgProjectLimit(ctx, tierType)
	if err != nil {
		return err
	}
	if limit <= 0 {
		return nil
	}
	full, err := s.orgSlotsFull(orgID, limit)
	if err != nil {
		return err
	}
	if full {
		return s.limitError(orgID, limit, tierType)
	}
	return nil
}

// orgSlotsFull reports whether the organisation holds every slot its limit allows. An unanswered count is an error.
func (s *ProvisioningService) orgSlotsFull(orgID string, limit int) (bool, error) {
	held, err := s.store.CountOrgProjects(orgID)
	if err != nil {
		return false, withDetail(ErrProjectStoreUnavailable, "count org projects: %v", err)
	}
	return storage.CheckOrgProjectSlot(held, limit) != nil, nil
}

// orgProjectLimit resolves how many projects the tier allows an organisation.
// Zero or less means unlimited, which is what self-hosted installs always get:
// they are not metered.
func (s *ProvisioningService) orgProjectLimit(ctx context.Context, tierType domain.TierType) (int, error) {
	if s.selfHostedMode {
		return 0, nil
	}
	if s.projectCap != nil {
		if limit, ok := s.projectCap(ctx, tierType); ok {
			return limit, nil
		}
	}
	tier, err := s.tierConfig(ctx, tierType)
	if err != nil {
		return 0, err
	}
	return tier.MaxProjects, nil
}

// createProjectRow registers the project row and takes its organisation's
// slot in the same step. Every path that brings a project into existence —
// provision and restore alike — goes through here, so the limit cannot be
// enforced on one and forgotten on the other.
func (s *ProvisioningService) createProjectRow(ctx context.Context, inst *domain.DatabaseInstance, tierType domain.TierType) error {
	limit, err := s.orgProjectLimit(ctx, tierType)
	if err != nil {
		return err
	}
	switch err := s.store.CreateWithinOrgLimit(inst, limit); {
	case err == nil:
		return nil
	case errors.Is(err, storage.ErrOrgProjectLimitReached):
		return s.limitError(inst.OrgID, limit, tierType)
	case errors.Is(err, storage.ErrProjectExists):
		return err
	case isPlanBudgetRefusal(err):
		return err
	default:
		return withDetail(ErrProjectStoreUnavailable, "create instance: %v", err)
	}
}

// OrgProjectLimit is the number of projects the organisation's current plan
// allows, with that plan; zero or less means unlimited. A restore into a new
// project takes one of them when it starts (EXC-639).
func (s *ProvisioningService) OrgProjectLimit(ctx context.Context, orgID string) (int, domain.TierType, error) {
	tier, err := s.orgTier(ctx, orgID)
	if err != nil {
		return 0, "", err
	}
	limit, err := s.orgProjectLimit(ctx, tier)
	return limit, tier, err
}

// orgProjectLimitFor resolves the project limit of an existing project's
// organisation from its current plan. Self-hosted installs are not metered.
func (s *ProvisioningService) orgProjectLimitFor(ctx context.Context, orgID string) (int, error) {
	if s.selfHostedMode {
		return 0, nil
	}
	tier, err := s.orgTier(ctx, orgID)
	if err != nil {
		return 0, err
	}
	return s.orgProjectLimit(ctx, tier)
}

// ErrOrgTierUnresolved refuses a project whose organisation's plan cannot be
// read. The plan decides the project's size and limit, so there is no default.
var ErrOrgTierUnresolved = errors.New("the organization's plan could not be determined")

// orgTier reads the plan of the organisation a new project is created in. The
// organisation record is the only source: a caller never chooses its tier.
func (s *ProvisioningService) orgTier(ctx context.Context, orgID string) (domain.TierType, error) {
	if s.orgStore == nil {
		return "", withDetail(ErrOrgTierUnresolved, "no organisation store")
	}
	org, err := s.orgStore.FindOrgByID(ctx, orgID)
	if err != nil {
		return "", withDetail(ErrOrgTierUnresolved, "%v", err)
	}
	if org == nil {
		return "", withDetail(ErrOrgTierUnresolved, "organisation not found")
	}
	if !domain.IsValidTier(org.Tier) {
		return "", withDetail(ErrOrgTierUnresolved, "organisation has tier %q", org.Tier)
	}
	return org.Tier, nil
}

// isPlanBudgetRefusal reports whether err says a step did not fit the org's plan budget.
func isPlanBudgetRefusal(err error) bool {
	var refusal *planbudget.Refusal
	return errors.As(err, &refusal)
}

// ProjectCap says how many projects a plan holds while the plan budget is on;
// ok is false when the budget is off or the plan has no number of its own.
type ProjectCap func(ctx context.Context, tier domain.TierType) (limit int, ok bool)

// SetProjectCap wires the plan budget's project count over the tier row's.
func (s *ProvisioningService) SetProjectCap(projectCap ProjectCap) { s.projectCap = projectCap }
