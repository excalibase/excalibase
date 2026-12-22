package handler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/go-chi/chi/v5"
	"k8s.io/apimachinery/pkg/api/resource"
)

// TierHandler exposes the platform's tier-config table. Listing is available to
// any platform role (the admin parent route applies PermViewAny); editing
// requires PermManageSetup (platform_admin) so only admins can resize tiers.
type TierHandler struct {
	store storage.TierConfigStore
	// nodes checks a multi-instance spec fits the platform; such a spec is
	// refused while it is unset.
	nodes NodePlacement
	// planChanged is told of every edit; it must not block the response.
	planChanged func()
	// appBuilds says whether git builds of apps are offered here; the plan hides their limits while not.
	appBuilds func() bool
	// projectCap is the plan budget's project count while it is on; it overrides the tier row's max_projects.
	projectCap func(ctx context.Context, tier domain.TierType) (int, bool)
}

// SetProjectCap wires the plan budget's project count, so the plan can say which number is really in force.
func (h *TierHandler) SetProjectCap(projectCap func(ctx context.Context, tier domain.TierType) (int, bool)) {
	h.projectCap = projectCap
}

// SetNodePlacement wires the check a multi-instance spec must pass.
func (h *TierHandler) SetNodePlacement(nodes NodePlacement) { h.nodes = nodes }

func NewTierHandler(store storage.TierConfigStore) *TierHandler {
	return &TierHandler{store: store}
}

// SetAppBuildsOn wires whether git builds of apps are offered here, which decides if the plan shows their limits.
func (h *TierHandler) SetAppBuildsOn(on func() bool) { h.appBuilds = on }

// SetPlanChangeHook runs after a plan is edited: an edit that lowers a cap
// re-runs the app disk rule on the apps it now caps (EXC-523).
func (h *TierHandler) SetPlanChangeHook(hook func()) { h.planChanged = hook }

// Routes mounts the tier-config endpoints (intended under /api/admin/tiers).
func (h *TierHandler) Routes(r chi.Router) {
	r.Get("/", h.List)
	r.With(auth.RequirePermission(auth.PermManageSetup)).Put("/{tier}", h.Update)
}

type tierConfigDTO struct {
	Tier domain.TierType `json:"tier"`
	// Version is sent back as If-Match so a save from an older read is refused.
	Version     int `json:"version"`
	MaxProjects int `json:"maxProjects"`
	// MaxProjectsInForce is the project count that really limits the plan, and MaxProjectsSource says where it
	// comes from: "tier" (this row) or "planBudget" (PLANBUDGET_*_MAX_PROJECTS while the plan budget is on, which
	// overrides the row). They are set on every read, so an edit of MaxProjects that the budget overrides is visible.
	MaxProjectsInForce *int   `json:"maxProjectsInForce,omitempty"`
	MaxProjectsSource  string `json:"maxProjectsSource,omitempty"`
	Instances          int    `json:"instances"`
	// MaxCopies is the most copies one database may run; left out keeps the plan's current value (EXC-952).
	MaxCopies   *int   `json:"maxCopies"`
	StorageSize string `json:"storageSize"`
	// MaxStorageSize is the disk a project may grow to (EXC-492).
	MaxStorageSize string `json:"maxStorageSize"`
	// MaxAppDiskSize is the largest disk one app may have (EXC-523).
	MaxAppDiskSize string `json:"maxAppDiskSize"`
	// MaxApps is how many apps one project may hold (EXC-524); required, so
	// an omitted field is never read as "no apps".
	MaxApps *int `json:"maxApps"`
	// MaxAppPreviews is optional: left out, the plan keeps its number (EXC-660).
	MaxAppPreviews *int   `json:"maxAppPreviews"`
	Memory         string `json:"memory"`
	CPU            string `json:"cpu"`
	BackupEnabled  bool   `json:"backupEnabled"`
	// AutoPauseAfterDays: idle days before an ACTIVE project is auto-paused
	// (warning one day earlier). 0 = never.
	AutoPauseAfterDays int `json:"autoPauseAfterDays"`
	// A project's Sites limits (EXC-620). Each one left out keeps the plan's
	// current value: they came after every script that sizes a plan.
	MaxSites              *int   `json:"maxSites"`
	MaxSiteDeployBytes    *int64 `json:"maxSiteDeployBytes"`
	MaxSiteFiles          *int   `json:"maxSiteFiles"`
	MaxSiteFileBytes      *int64 `json:"maxSiteFileBytes"`
	MaxSiteDeploysPerHour *int   `json:"maxSiteDeploysPerHour"`
	MaxSiteCustomDomains  *int   `json:"maxSiteCustomDomains"`
	// Server-rendered sites per project and their code size (EXC-661).
	MaxServerSites           *int   `json:"maxServerSites"`
	MaxSiteServerBundleBytes *int64 `json:"maxSiteServerBundleBytes"`
	MaxSiteServerCPUMillis   *int   `json:"maxSiteServerCpuMs"`
	MaxSiteServerSubrequests *int   `json:"maxSiteServerSubrequests"`
	MaxSitePreviews          *int   `json:"maxSitePreviews"`
	// One git build's limits (EXC-354); each one left out keeps the plan's current value.
	SiteBuildCPUMillis      *int    `json:"siteBuildCpuMillis"`
	SiteBuildMemory         *string `json:"siteBuildMemory"`
	SiteBuildDisk           *string `json:"siteBuildDisk"`
	SiteBuildTimeoutSeconds *int    `json:"siteBuildTimeoutSeconds"`
	SiteBuildConcurrency    *int    `json:"siteBuildConcurrency"`
	appBuildLimitsDTO
}

func toTierDTO(tier domain.TierType, tc config.TierConfig) tierConfigDTO {
	return tierConfigDTO{
		Tier:           tier,
		Version:        tc.Version,
		MaxProjects:    tc.MaxProjects,
		Instances:      tc.Instances,
		MaxCopies:      &tc.MaxCopies,
		StorageSize:    tc.StorageSize,
		MaxStorageSize: tc.MaxStorageSize,
		MaxAppDiskSize: tc.MaxAppDiskSize,
		MaxApps:        &tc.MaxApps,
		MaxAppPreviews: &tc.MaxAppPreviews,
		Memory:         tc.Memory,
		CPU:            tc.CPU,
		BackupEnabled:  tc.BackupEnabled,

		AutoPauseAfterDays: tc.AutoPauseAfterDays,

		MaxSites:                 &tc.Sites.MaxSites,
		MaxSiteDeployBytes:       &tc.Sites.MaxDeployBytes,
		MaxSiteFiles:             &tc.Sites.MaxFiles,
		MaxSiteFileBytes:         &tc.Sites.MaxFileBytes,
		MaxSiteDeploysPerHour:    &tc.Sites.MaxDeploysPerHour,
		MaxSiteCustomDomains:     &tc.Sites.MaxCustomDomains,
		MaxServerSites:           &tc.Sites.MaxServerSites,
		MaxSiteServerBundleBytes: &tc.Sites.MaxServerBundleBytes,
		MaxSiteServerCPUMillis:   &tc.Sites.MaxServerCPUMillis,
		MaxSiteServerSubrequests: &tc.Sites.MaxServerSubrequests,
		MaxSitePreviews:          &tc.Sites.MaxPreviews,

		SiteBuildCPUMillis:      &tc.SiteBuilds.CPUMillis,
		SiteBuildMemory:         &tc.SiteBuilds.Memory,
		SiteBuildDisk:           &tc.SiteBuilds.Disk,
		SiteBuildTimeoutSeconds: &tc.SiteBuilds.TimeoutSeconds,
		SiteBuildConcurrency:    &tc.SiteBuilds.Concurrency,

		appBuildLimitsDTO: toAppBuildLimitsDTO(tc.AppBuilds),
	}
}

// List returns every configured tier.
func (h *TierHandler) List(w http.ResponseWriter, r *http.Request) {
	m, err := h.store.ListTierConfigs(r.Context())
	if err != nil {
		httpError(w, "list tiers: "+safeError(err), http.StatusInternalServerError)
		return
	}
	out := make([]tierConfigDTO, 0, len(m))
	for tier, tc := range m {
		out = append(out, h.shown(r.Context(), toTierDTO(tier, tc)))
	}
	writeJSON(w, out)
}

// Update upserts the spec for one tier. The tier is taken from the URL, not the
// body, so a typo can't create a phantom tier.
func (h *TierHandler) Update(w http.ResponseWriter, r *http.Request) {
	tier := domain.TierType(chi.URLParam(r, "tier"))
	if !domain.IsValidTier(tier) {
		httpError(w, "unknown tier: "+string(tier), http.StatusBadRequest)
		return
	}
	expectedVersion, ok := tierVersionPrecondition(w, r)
	if !ok {
		return
	}
	var dto tierConfigDTO
	if err := json.NewDecoder(r.Body).Decode(&dto); err != nil {
		httpError(w, "bad request body: "+safeError(err), http.StatusBadRequest)
		return
	}
	tc := config.TierConfig{
		MaxProjects:    dto.MaxProjects,
		Instances:      dto.Instances,
		StorageSize:    dto.StorageSize,
		MaxStorageSize: dto.MaxStorageSize,
		MaxAppDiskSize: dto.MaxAppDiskSize,
		MaxApps:        requiredCount(dto.MaxApps),
		Memory:         dto.Memory,
		CPU:            dto.CPU,
		BackupEnabled:  dto.BackupEnabled,

		AutoPauseAfterDays: dto.AutoPauseAfterDays,
	}
	current, err := h.currentPlan(r.Context(), tier)
	if err != nil {
		httpError(w, "read tier: "+safeError(err), http.StatusInternalServerError)
		return
	}
	tc.MaxCopies = current.MaxCopies
	if dto.MaxCopies != nil {
		tc.MaxCopies = *dto.MaxCopies
	}
	tc.MaxAppPreviews = current.MaxAppPreviews
	if dto.MaxAppPreviews != nil {
		tc.MaxAppPreviews = *dto.MaxAppPreviews
	}
	tc.Sites = dto.siteLimits(current.Sites)
	tc.SiteBuilds = dto.siteBuildLimits(current.SiteBuilds)
	tc.AppBuilds = current.AppBuilds
	if h.appBuildsOn() {
		tc.AppBuilds = dto.appBuildLimitsDTO.overlay(current.AppBuilds)
	}
	if err := validateTierConfig(tc); err != nil {
		httpError(w, safeError(err), http.StatusBadRequest)
		return
	}
	if !h.planOrderKept(w, r, tier, tc, current) {
		return
	}
	if !h.instancesFitThePlatform(w, r, tier, tc.Instances) {
		return
	}
	version, err := h.store.UpsertTierConfig(r.Context(), tier, tc, expectedVersion)
	if errors.Is(err, storage.ErrTierVersionConflict) {
		httpError(w, err.Error(), http.StatusPreconditionFailed)
		return
	}
	if err != nil {
		httpError(w, "update tier: "+safeError(err), http.StatusInternalServerError)
		return
	}
	if h.planChanged != nil {
		h.planChanged()
	}
	tc.Version = version
	w.Header().Set("ETag", strconv.Itoa(version))
	writeJSON(w, h.shown(r.Context(), toTierDTO(tier, tc)))
}

// tierVersionPrecondition reads If-Match, the version the edit was made from,
// as apps do. Without one the write is unconditional: scripts that size a plan
// send a literal spec, while Studio always sends the version it read.
func tierVersionPrecondition(w http.ResponseWriter, r *http.Request) (*int, bool) {
	raw := strings.Trim(strings.TrimSpace(r.Header.Get("If-Match")), `"`)
	if raw == "" {
		return nil, true
	}
	version, err := strconv.Atoi(raw)
	if err != nil || version < 0 {
		httpError(w, "If-Match must be the version the tier was read at", http.StatusBadRequest)
		return nil, false
	}
	return &version, true
}

// requiredCount reads an omitted count as -1, which validation refuses, so an
// absent field is never taken as zero.
func requiredCount(value *int) int {
	if value == nil {
		return -1
	}
	return *value
}

// currentPlan is the plan as stored, else its built-in one, for the limits an edit leaves out.
func (h *TierHandler) currentPlan(ctx context.Context, tier domain.TierType) (config.TierConfig, error) {
	stored, found, err := h.store.GetTierConfig(ctx, tier)
	if err != nil {
		return config.TierConfig{}, err
	}
	if found {
		return stored, nil
	}
	if builtin, err := config.GetTierConfig(tier); err == nil {
		return builtin, nil
	}
	// A plan with no row and no built-in has no limits to keep: the body must name them all.
	return config.TierConfig{}, nil
}

// siteBuildLimits overlays the build limits the body names on the plan's current ones.
func (dto tierConfigDTO) siteBuildLimits(current config.SiteBuildTierLimits) config.SiteBuildTierLimits {
	out := current
	if dto.SiteBuildCPUMillis != nil {
		out.CPUMillis = *dto.SiteBuildCPUMillis
	}
	if dto.SiteBuildMemory != nil {
		out.Memory = *dto.SiteBuildMemory
	}
	if dto.SiteBuildDisk != nil {
		out.Disk = *dto.SiteBuildDisk
	}
	if dto.SiteBuildTimeoutSeconds != nil {
		out.TimeoutSeconds = *dto.SiteBuildTimeoutSeconds
	}
	if dto.SiteBuildConcurrency != nil {
		out.Concurrency = *dto.SiteBuildConcurrency
	}
	return out
}

// siteLimits overlays the limits the body names on the plan's current ones.
func (dto tierConfigDTO) siteLimits(current config.SiteTierLimits) config.SiteTierLimits {
	out := current
	if dto.MaxSites != nil {
		out.MaxSites = *dto.MaxSites
	}
	if dto.MaxSiteDeployBytes != nil {
		out.MaxDeployBytes = *dto.MaxSiteDeployBytes
	}
	if dto.MaxSiteFiles != nil {
		out.MaxFiles = *dto.MaxSiteFiles
	}
	if dto.MaxSiteFileBytes != nil {
		out.MaxFileBytes = *dto.MaxSiteFileBytes
	}
	if dto.MaxSiteDeploysPerHour != nil {
		out.MaxDeploysPerHour = *dto.MaxSiteDeploysPerHour
	}
	if dto.MaxSiteCustomDomains != nil {
		out.MaxCustomDomains = *dto.MaxSiteCustomDomains
	}
	if dto.MaxServerSites != nil {
		out.MaxServerSites = *dto.MaxServerSites
	}
	if dto.MaxSiteServerBundleBytes != nil {
		out.MaxServerBundleBytes = *dto.MaxSiteServerBundleBytes
	}
	if dto.MaxSiteServerCPUMillis != nil {
		out.MaxServerCPUMillis = *dto.MaxSiteServerCPUMillis
	}
	if dto.MaxSiteServerSubrequests != nil {
		out.MaxServerSubrequests = *dto.MaxSiteServerSubrequests
	}
	if dto.MaxSitePreviews != nil {
		out.MaxPreviews = *dto.MaxSitePreviews
	}
	return out
}

// maxAppsPerProjectCeiling bounds an admin's edit; a project's namespace quota
// and capacity admission still decide what actually runs.
const maxAppsPerProjectCeiling = 1000

// maxAppPreviewsCap bounds an admin's edit of the live previews a project may hold across its apps.
const maxAppPreviewsCap = 100

// validateTierConfig rejects specs that would produce an invalid CNPG cluster.
// Quantity strings (cpu/memory/storage) are required and non-empty; instances
// must be at least 1; maxProjects and autoPauseAfterDays are non-negative (0 =
// unlimited / never).
func validateTierConfig(tc config.TierConfig) error {
	if tc.Instances < 1 {
		return errors.New("instances must be >= 1")
	}
	if tc.MaxCopies < 1 || tc.MaxCopies > domain.MaxDatabaseCopies {
		return fmt.Errorf("maxCopies must be between 1 and %d", domain.MaxDatabaseCopies)
	}
	if tc.MaxProjects < 0 {
		return errors.New("maxProjects must be >= 0")
	}
	if tc.AutoPauseAfterDays < 0 {
		return errors.New("autoPauseAfterDays must be >= 0 (0 = never)")
	}
	if tc.CPU == "" || tc.Memory == "" || tc.StorageSize == "" {
		return errors.New("cpu, memory and storageSize are required")
	}
	if !positiveQuantity(tc.CPU) {
		return errors.New("cpu must be a CPU quantity above zero such as 500m or 2")
	}
	if !positiveQuantity(tc.Memory) {
		return errors.New("memory must be a memory quantity above zero such as 512Mi or 4Gi")
	}
	if _, err := tc.SlotWALKeepSize(); err != nil {
		return errors.New("storageSize must be a storage quantity such as 5Gi")
	}
	if err := validateMaxStorage(tc); err != nil {
		return err
	}
	if tc.MaxApps < 0 || tc.MaxApps > maxAppsPerProjectCeiling {
		return fmt.Errorf("maxApps is required, between 0 and %d (0 offers no apps)", maxAppsPerProjectCeiling)
	}
	if tc.MaxAppPreviews < 0 || tc.MaxAppPreviews > maxAppPreviewsCap {
		return fmt.Errorf("maxAppPreviews must be between 0 and %d (0 offers none)", maxAppPreviewsCap)
	}
	if _, err := apphost.PlanDiskBytes(tc.MaxAppDiskSize); err != nil {
		return errors.New("maxAppDiskSize must be a whole number of gibibytes such as 20Gi (0Gi offers no app disks)")
	}
	if err := validateSiteLimits(tc.Sites); err != nil {
		return err
	}
	if err := validateSiteBuildLimits(tc.SiteBuilds); err != nil {
		return err
	}
	return validateAppBuildLimits(tc.AppBuilds)
}

// Bounds on an admin's Sites edit. A file above 25 MiB is refused by
// Cloudflare whatever the plan; a deploy is spooled to our disk whole.
const (
	maxSitesCeiling          = 1000
	minSiteDeployBytes       = int64(1) << 20
	maxSiteDeployBytesCeil   = int64(1) << 30
	maxSiteFilesCeiling      = 100_000
	maxSiteFileBytesCeiling  = int64(25) << 20
	maxSiteDeploysPerHourCap = 1000
	// Cloudflare includes 100 custom hostnames per zone; every one after is billed.
	maxSiteCustomDomainsCap = 100
	// Cloudflare refuses a Worker above 64 MiB uncompressed.
	minSiteServerBundleBytes = int64(1) << 20
	maxSiteServerBundleBytes = int64(64) << 20
	// Cloudflare's own ceilings for one request of a Worker.
	minSiteServerCPUMillis   = 10
	maxSiteServerCPUMillis   = 300_000
	maxSiteServerSubrequests = 10_000
	// Each live preview is one Worker script; the install's own cap still applies (EXC-660).
	maxSitePreviewsCap = 100
)

func validateSiteLimits(limits config.SiteTierLimits) error {
	if err := validateServerSiteLimits(limits); err != nil {
		return err
	}
	if limits.MaxPreviews < 0 || limits.MaxPreviews > maxSitePreviewsCap {
		return fmt.Errorf("maxSitePreviews must be between 0 and %d (0 offers none)", maxSitePreviewsCap)
	}
	if limits.MaxCustomDomains < 0 || limits.MaxCustomDomains > maxSiteCustomDomainsCap {
		return fmt.Errorf("maxSiteCustomDomains must be between 0 and %d (0 offers none)", maxSiteCustomDomainsCap)
	}
	if limits.MaxSites < 0 || limits.MaxSites > maxSitesCeiling {
		return fmt.Errorf("maxSites must be between 0 and %d (0 offers no sites)", maxSitesCeiling)
	}
	if limits.MaxDeployBytes < minSiteDeployBytes || limits.MaxDeployBytes > maxSiteDeployBytesCeil {
		return fmt.Errorf("maxSiteDeployBytes must be between %d (1 MiB) and %d (1 GiB)", minSiteDeployBytes, maxSiteDeployBytesCeil)
	}
	if limits.MaxFiles < 1 || limits.MaxFiles > maxSiteFilesCeiling {
		return fmt.Errorf("maxSiteFiles must be between 1 and %d", maxSiteFilesCeiling)
	}
	if limits.MaxFileBytes < 1 || limits.MaxFileBytes > maxSiteFileBytesCeiling {
		return fmt.Errorf("maxSiteFileBytes must be between 1 and %d (25 MiB, the CDN's own limit)", maxSiteFileBytesCeiling)
	}
	if limits.MaxDeploysPerHour < 1 || limits.MaxDeploysPerHour > maxSiteDeploysPerHourCap {
		return fmt.Errorf("maxSiteDeploysPerHour must be between 1 and %d", maxSiteDeploysPerHourCap)
	}
	return nil
}

// validateServerSiteLimits bounds what a plan's server-rendered sites (EXC-661) may use.
func validateServerSiteLimits(limits config.SiteTierLimits) error {
	if limits.MaxServerSites < 0 || limits.MaxServerSites > maxSitesCeiling {
		return fmt.Errorf("maxServerSites must be between 0 and %d (0 offers none)", maxSitesCeiling)
	}
	if limits.MaxServerBundleBytes < minSiteServerBundleBytes || limits.MaxServerBundleBytes > maxSiteServerBundleBytes {
		return fmt.Errorf("maxSiteServerBundleBytes must be between %d (1 MiB) and %d (64 MiB)", minSiteServerBundleBytes, maxSiteServerBundleBytes)
	}
	if limits.MaxServerCPUMillis < minSiteServerCPUMillis || limits.MaxServerCPUMillis > maxSiteServerCPUMillis {
		return fmt.Errorf("maxSiteServerCpuMs must be between %d and %d", minSiteServerCPUMillis, maxSiteServerCPUMillis)
	}
	if limits.MaxServerSubrequests < 1 || limits.MaxServerSubrequests > maxSiteServerSubrequests {
		return fmt.Errorf("maxSiteServerSubrequests must be between 1 and %d", maxSiteServerSubrequests)
	}
	return nil
}

func positiveQuantity(value string) bool {
	quantity, err := resource.ParseQuantity(value)
	return err == nil && quantity.Sign() > 0
}

// validateMaxStorage requires the disk a project may grow to, no smaller than
// the disk it starts with.
func validateMaxStorage(tc config.TierConfig) error {
	limit, err := resource.ParseQuantity(tc.MaxStorageSize)
	if err != nil {
		return errors.New("maxStorageSize must be a storage quantity such as 500Gi")
	}
	start, err := resource.ParseQuantity(tc.StorageSize)
	if err != nil || limit.Cmp(start) < 0 {
		return errors.New("maxStorageSize must be at least storageSize")
	}
	return nil
}

// instancesFitThePlatform refuses a spec with more instances than the
// platform has nodes for, and reports whether it may be stored.
func (h *TierHandler) instancesFitThePlatform(w http.ResponseWriter, r *http.Request, tier domain.TierType, instances int) bool {
	if instances <= 1 {
		return true
	}
	if h.nodes == nil {
		httpError(w, errNodePlacementUnchecked, http.StatusServiceUnavailable)
		return false
	}
	check := h.nodes.RequireNodeCount
	if editor, ok := h.nodes.(planEditGuard); ok {
		check = editor.RequireNodesForPlanEdit
	}
	err := check(r.Context(), tier, instances)
	if err == nil {
		return true
	}
	if !writeNodePlacementError(w, err) {
		log.Printf("tier update refused: %v", err)
		httpError(w, errNodePlacementUnchecked, http.StatusServiceUnavailable)
	}
	return false
}

// Bounds on an admin's build edit: at least the 2 CPUs gVisor needs, at most what one build node can give.
const (
	maxSiteBuildCPUMillis   = 16_000
	minSiteBuildTimeout     = 60
	maxSiteBuildTimeout     = 2 * 60 * 60
	maxSiteBuildConcurrency = 20
)

var (
	minSiteBuildMemory = resource.MustParse("512Mi")
	maxSiteBuildMemory = resource.MustParse("32Gi")
	minSiteBuildDisk   = resource.MustParse("1Gi")
	maxSiteBuildDisk   = resource.MustParse("100Gi")
)

func validateSiteBuildLimits(limits config.SiteBuildTierLimits) error {
	if limits.CPUMillis < config.MinSiteBuildCPUMillis || limits.CPUMillis > maxSiteBuildCPUMillis {
		return fmt.Errorf("siteBuildCpuMillis must be between %d and %d: gVisor bills its overhead to the build's own CPU",
			config.MinSiteBuildCPUMillis, maxSiteBuildCPUMillis)
	}
	if err := quantityBetween("siteBuildMemory", limits.Memory, minSiteBuildMemory, maxSiteBuildMemory); err != nil {
		return err
	}
	if err := quantityBetween("siteBuildDisk", limits.Disk, minSiteBuildDisk, maxSiteBuildDisk); err != nil {
		return err
	}
	if limits.TimeoutSeconds < minSiteBuildTimeout || limits.TimeoutSeconds > maxSiteBuildTimeout {
		return fmt.Errorf("siteBuildTimeoutSeconds must be between %d and %d", minSiteBuildTimeout, maxSiteBuildTimeout)
	}
	if limits.Concurrency < 1 || limits.Concurrency > maxSiteBuildConcurrency {
		return fmt.Errorf("siteBuildConcurrency must be between 1 and %d", maxSiteBuildConcurrency)
	}
	return nil
}

func quantityBetween(field, raw string, low, high resource.Quantity) error {
	parsed, err := resource.ParseQuantity(raw)
	if err != nil || parsed.Cmp(low) < 0 || parsed.Cmp(high) > 0 {
		return fmt.Errorf("%s must be a size between %s and %s", field, low.String(), high.String())
	}
	return nil
}
