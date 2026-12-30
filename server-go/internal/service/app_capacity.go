package service

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/k8s"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"k8s.io/apimachinery/pkg/api/resource"
)

var (
	// ErrAppCapacity refuses a rollout the cluster has no room for; the numbers go to the log only.
	ErrAppCapacity = errors.New(domain.MsgNoRoomYet)
	// ErrAppNoSandboxNode: no node carries the app's sandbox runtime, so no
	// amount of waiting admits it; the operator has to provide one.
	ErrAppNoSandboxNode = errors.New("We can't start this app right now. Please contact support.")
	// ErrAppOverPlan refuses more copies than the organisation's plan allows.
	ErrAppOverPlan = errors.New("the plan does not allow this many copies")
)

type overPlanError struct {
	tier    domain.TierType
	allowed int
}

func (e *overPlanError) Error() string {
	return fmt.Sprintf("%s: the %s plan allows at most %d", ErrAppOverPlan, e.tier, e.allowed)
}

func (e *overPlanError) Unwrap() error { return ErrAppOverPlan }

// CustomerSentence is what the customer reads of this refusal.
func (e *overPlanError) CustomerSentence() string { return e.Error() }

// PlanTiers answers which plan sizes a project's apps: its organisation's, as it is now.
type PlanTiers interface {
	ProjectPlanTier(ctx context.Context, projectID string) (domain.TierType, error)
}

type OrgFinder interface {
	FindOrgByID(ctx context.Context, id string) (*domain.Org, error)
}

type orgPlanTiers struct {
	instances storage.InstanceStore
	orgs      OrgFinder
}

func NewOrgPlanTiers(instances storage.InstanceStore, orgs OrgFinder) PlanTiers {
	return orgPlanTiers{instances: instances, orgs: orgs}
}

func (p orgPlanTiers) ProjectPlanTier(ctx context.Context, projectID string) (domain.TierType, error) {
	inst, err := p.instances.FindByProjectID(projectID)
	if err != nil {
		return "", withDetail(ErrOrgTierUnresolved, "%v", err)
	}
	if inst == nil || inst.OrgID == "" {
		return "", withDetail(ErrOrgTierUnresolved, "project has no organisation")
	}
	org, err := p.orgs.FindOrgByID(ctx, inst.OrgID)
	if err != nil {
		return "", withDetail(ErrOrgTierUnresolved, "%v", err)
	}
	if org == nil || !domain.IsValidTier(org.Tier) {
		return "", withDetail(ErrOrgTierUnresolved, "organisation missing or on an unknown plan")
	}
	return org.Tier, nil
}

func (s *AppDeployService) SetPlanTiers(plans PlanTiers) { s.plans = plans }

// SetCapacityHeadroom holds back this share of the cluster from apps, as it is from databases.
func (s *AppDeployService) SetCapacityHeadroom(percent int) { s.headroomPercent = percent }

// planTier sizes the rollout by the plan the organisation is on now, so an
// older deploy rolled out again cannot keep a size the organisation left.
func (s *AppDeployService) planTier(ctx context.Context, projectID string, replicas int) (domain.TierType, config.AppTierConfig, error) {
	if s.plans == nil {
		return "", config.AppTierConfig{}, withDetail(ErrOrgTierUnresolved, "no plan source")
	}
	tierType, err := s.plans.ProjectPlanTier(ctx, projectID)
	if err != nil {
		return "", config.AppTierConfig{}, err
	}
	tier, err := config.GetAppTierConfig(tierType)
	if err != nil {
		return "", config.AppTierConfig{}, withDetail(ErrOrgTierUnresolved, "%v", err)
	}
	if replicas > tier.MaxReplicas {
		return "", config.AppTierConfig{}, &overPlanError{tier: tierType, allowed: tier.MaxReplicas}
	}
	return tierType, tier, nil
}

// appTier is the size an app runs at: the plan's, except a pull request preview, which stays at the smallest tier
// however large the plan is, so a push can never grow it (EXC-660).
func (s *AppDeployService) appTier(ctx context.Context, app *apphost.App, replicas int) (domain.TierType, config.AppTierConfig, error) {
	if app.PreviewOf == "" {
		return s.planTier(ctx, app.ProjectID, replicas)
	}
	tier, err := config.GetAppTierConfig(domain.Free)
	if err != nil {
		return "", config.AppTierConfig{}, withDetail(ErrOrgTierUnresolved, "%v", err)
	}
	if replicas > tier.MaxReplicas {
		return "", config.AppTierConfig{}, &overPlanError{tier: domain.Free, allowed: tier.MaxReplicas}
	}
	return domain.Free, tier, nil
}

// admit refuses a rollout the cluster has no room for, and anything the cluster
// cannot answer refuses rather than admits. A rolling update runs at most one
// pod over the replica count, so the peak is that many pods of the larger of
// the new and old sizes; the app's live pods already count as requested.
// Pods still terminating keep their requests until they exit, so they are
// never counted as room. Other deploys still rolling out are charged their
// full size, since their new pods may not exist yet.
func (s *AppDeployService) admit(ctx context.Context, namespace string, deploy *apphost.Deploy, tier config.AppTierConfig, replicas int) error {
	return s.admitSlots(ctx, namespace, deploy, tier, replicas, false)
}

// admitSlots is admit for a deploy that may run its new version in a second slot: the old copies keep running,
// so the peak is a whole second set of copies, not one more pod (EXC-918).
func (s *AppDeployService) admitSlots(ctx context.Context, namespace string, deploy *apphost.Deploy, tier config.AppTierConfig, replicas int, twoSlots bool) error {
	if replicas == 0 {
		return nil
	}
	placement, err := s.runtime.RuntimeClassPlacement(ctx, s.render.RuntimeClass)
	if err != nil {
		return withDetail(ErrAppCapacity, "%v", err)
	}
	podCPU, podMem, err := requestFootprint(tier.CPURequest, tier.MemoryRequest, placement)
	if err != nil {
		return withDetail(ErrAppCapacity, "%v", err)
	}
	live, err := s.runtime.LiveAppPods(ctx, namespace, deploy.AppID)
	if err != nil {
		return withDetail(ErrAppCapacity, "%v", err)
	}
	surge := rolloutSurge(live)
	if twoSlots {
		surge = replicas
	}
	needCPU, needMem, perCPU, perMem := rolloutNeed(live, replicas, surge, podCPU, podMem)
	needPods := int64(max(live.Count, replicas+surge) - live.Count)
	reserved, err := s.reservedByOtherRollouts(deploy, placement)
	if err != nil {
		return withDetail(ErrAppCapacity, "%v", err)
	}
	return s.clusterHolds(ctx, placement, podNeed{cpu: needCPU, mem: needMem, perCPU: perCPU, perMem: perMem, pods: needPods},
		reserved, "app "+deploy.AppID)
}

type podNeed struct{ cpu, mem, perCPU, perMem, pods int64 }

// clusterHolds is the room check every admission ends in; anything the cluster cannot answer refuses.
func (s *AppDeployService) clusterHolds(ctx context.Context, placement k8s.RuntimePlacement, need podNeed,
	reserved reservation, who string) error {
	reservedCPU, reservedMem := reserved.cpuMilli, reserved.memBytes
	capacity, err := s.runtime.GetClusterCapacity(ctx)
	if err != nil {
		return withDetail(ErrAppCapacity, "%v", err)
	}
	if capacity.AllocatableCPUMilli == 0 || capacity.AllocatableMemBytes == 0 {
		return withDetail(ErrAppCapacity, "the cluster reports no allocatable capacity")
	}
	if !anyNodeMatches(capacity, placement.NodeSelector) {
		return withDetail(ErrAppNoSandboxNode, "runtime class %q", s.render.RuntimeClass)
	}
	capacity.HeadroomPercent = s.headroomPercent
	if err := requirePodSlots(capacity, need.pods+reserved.pods, who); err != nil {
		return err
	}
	if capacity.FreeCPUMilli()-reservedCPU < need.cpu || capacity.FreeMemBytes()-reservedMem < need.mem ||
		!anyNodeFits(capacity, placement.NodeSelector, need.perCPU, need.perMem) {
		log.Printf("INFO: %s refused: need %dm/%d (one pod %dm/%d) free %dm/%d reserved %dm/%d headroom %d%%",
			who, need.cpu, need.mem, need.perCPU, need.perMem, capacity.FreeCPUMilli(), capacity.FreeMemBytes(),
			reservedCPU, reservedMem, capacity.HeadroomPercent)
		return ErrAppCapacity
	}
	return nil
}

// AdmitNewApps asks whether apps not yet created, with these replica counts,
// fit together at the project's plan size (EXC-526): a template is refused
// before anything is made, rather than half deployed.
func (s *AppDeployService) AdmitNewApps(ctx context.Context, projectID string, replicas []int) error {
	total := 0
	for _, count := range replicas {
		if _, _, err := s.planTier(ctx, projectID, count); err != nil {
			return err
		}
		total += count
	}
	if total == 0 {
		return nil
	}
	_, tier, err := s.planTier(ctx, projectID, 0)
	if err != nil {
		return err
	}
	placement, err := s.runtime.RuntimeClassPlacement(ctx, s.render.RuntimeClass)
	if err != nil {
		return withDetail(ErrAppCapacity, "%v", err)
	}
	podCPU, podMem, err := requestFootprint(tier.CPURequest, tier.MemoryRequest, placement)
	if err != nil {
		return withDetail(ErrAppCapacity, "%v", err)
	}
	reserved, err := s.reservedByOtherRollouts(&apphost.Deploy{}, placement)
	if err != nil {
		return withDetail(ErrAppCapacity, "%v", err)
	}
	need := podNeed{cpu: int64(total) * podCPU, mem: int64(total) * podMem, perCPU: podCPU, perMem: podMem, pods: int64(total)}
	return s.clusterHolds(ctx, placement, need, reserved, "new apps of project "+projectID)
}

func rolloutNeed(live k8s.AppPods, replicas, surge int, podCPU, podMem int64) (needCPU, needMem, perCPU, perMem int64) {
	peak := int64(max(live.Count, replicas+surge))
	perCPU, perMem = max(podCPU, live.MaxCPUMilli), max(podMem, live.MaxMemBytes)
	return max(peak*perCPU-live.CPUMilli, 0), max(peak*perMem-live.MemBytes, 0), podCPU, podMem
}

// rolloutSurge is the one pod a rolling update runs over the replica count.
func rolloutSurge(live k8s.AppPods) int {
	if live.Count > 0 {
		return 1
	}
	return 0
}

func anyNodeMatches(capacity k8s.ClusterCapacity, selector map[string]string) bool {
	for _, node := range capacity.Nodes {
		if node.Matches(selector) {
			return true
		}
	}
	return false
}

func anyNodeFits(capacity k8s.ClusterCapacity, selector map[string]string, cpu, mem int64) bool {
	for _, node := range capacity.Nodes {
		if node.Matches(selector) && node.Fits(cpu, mem, capacity.HeadroomPercent) && node.HasPodSlots(1) {
			return true
		}
	}
	return false
}

// reservedByOtherRollouts charges every other app's unfinished deploy its full
// size, so two deploys admitted together cannot both count the same room.
func (s *AppDeployService) reservedByOtherRollouts(self *apphost.Deploy, placement k8s.RuntimePlacement) (reservation, error) {
	var total reservation
	unfinished, err := s.deploys.ListUnfinished()
	if err != nil {
		return reservation{}, fmt.Errorf("list unfinished deploys: %w", err)
	}
	for _, other := range unfinished {
		if other.ID == self.ID || other.AppID == self.AppID || other.Spec.Replicas == 0 {
			continue
		}
		cpu, mem, err := requestFootprint(other.Spec.Resources.CPURequest, other.Spec.Resources.MemoryRequest, placement)
		if err != nil {
			return reservation{}, fmt.Errorf("deploy %s: %w", other.ID, err)
		}
		pods := int64(other.Spec.Replicas + 1)
		total.cpuMilli += pods * cpu
		total.memBytes += pods * mem
		total.pods += pods
	}
	return total, nil
}

// reservation is what the deploys still rolling out will take: their pods, and
// the room those pods ask for.
type reservation struct{ cpuMilli, memBytes, pods int64 }

// requestFootprint is one pod as the scheduler charges it: its requests plus the sandbox's overhead.
func requestFootprint(cpuRequest, memRequest string, placement k8s.RuntimePlacement) (cpuMilli, memBytes int64, err error) {
	cpu, err := resource.ParseQuantity(cpuRequest)
	if err != nil {
		return 0, 0, fmt.Errorf("parse cpu request %q: %w", cpuRequest, err)
	}
	mem, err := resource.ParseQuantity(memRequest)
	if err != nil {
		return 0, 0, fmt.Errorf("parse memory request %q: %w", memRequest, err)
	}
	return cpu.MilliValue() + placement.OverheadCPUMilli, mem.Value() + placement.OverheadMemBytes, nil
}
