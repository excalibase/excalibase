package planbudget

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// OrgLockSpace is the advisory-lock space the per-org lock lives in. Creating a
// project, deleting an org and every budget step queue on this one lock.
const OrgLockSpace = 421

// Querier is the part of *sql.Tx the gate uses; every step runs inside the
// caller's own transaction.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Gate admits growth against an org's plan. The zero value admits everything.
type Gate struct {
	on       func(context.Context) bool
	plans    config.PlanBudgetConfig
	observer Observer
	zero     ZeroCheck
	refused  atomic.Pointer[RefusalHook]
}

// ZeroCheck says whether an org's credit is used up. It runs under the org lock,
// inside the step's transaction. A gate with none always uses the plan's budget.
type ZeroCheck func(ctx context.Context, q Querier, orgID string) (bool, error)

// SetZeroCheck is set once at boot, before the gate is shared, and only while credit is metered.
func (g *Gate) SetZeroCheck(check ZeroCheck) { g.zero = check }

// ChecksCredit reports whether the gate asks about an org's credit before it admits growth.
func (g *Gate) ChecksCredit() bool { return g != nil && g.zero != nil }

// Observer is told, under the org lock and before a step changes anything, which
// org is about to change. It runs inside the step's transaction, so it must
// leave that transaction usable and can never refuse the step.
type Observer func(ctx context.Context, tx Querier, orgID string)

// SetObserver is set once at boot, before the gate is shared.
func (g *Gate) SetObserver(observer Observer) { g.observer = observer }

// Observes reports whether a step is observed now: the gate is on and has an observer.
func (g *Gate) Observes(ctx context.Context) bool { return g.Active(ctx) && g.observer != nil }

// RefusalHook is told, after a step is refused, which org it stopped. It runs inside the step's
// transaction under the org lock, so it must return at once and never fail the step.
type RefusalHook func(ctx context.Context, orgID string, refusal *Refusal)

// SetRefusalHook is wired once at boot, right after the gate is built; the hook is read atomically, so a
// step that races the wiring sees either none or the whole hook.
func (g *Gate) SetRefusalHook(hook RefusalHook) { g.refused.Store(&hook) }

// NewGate reads the plan numbers once; on says whether the feature is on now.
func NewGate(on func(context.Context) bool, plans config.PlanBudgetConfig) *Gate {
	return &Gate{on: on, plans: plans}
}

// Active reports whether the gate checks anything now.
func (g *Gate) Active(ctx context.Context) bool {
	return g != nil && g.on != nil && g.on(ctx)
}

func (g *Gate) plan(tier string) (config.PlanNumbers, bool) {
	switch strings.ToUpper(tier) {
	case string(domain.Free):
		return g.plans.Free, true
	case string(domain.Standard):
		return g.plans.Standard, true
	default:
		return config.PlanNumbers{}, false
	}
}

// Ceiling is what a plan allows; ok is false for a plan with no budget.
func (g *Gate) Ceiling(tier string) (Size, bool) {
	plan, ok := g.plan(tier)
	if !ok {
		return Size{}, false
	}
	return Size{
		CPUMilli:    int64(plan.CPUMilli),
		MemoryBytes: int64(plan.MemoryMiB) << 20,
		DiskBytes:   int64(plan.DiskGiB) << 30,
		Services:    int64(plan.MaxServices),
	}, true
}

// Delta says how much a step grows or shrinks the org's reservation. It is
// called after the org lock is held, so it reads state nobody else is changing.
type Delta func(ctx context.Context) (Size, error)

// Admit takes the org lock, then, for a step that grows something, refuses it
// when the org's reservation plus the growth passes its ceiling. The caller
// writes its own state change in the same transaction before it commits.
// A step that only shrinks never reads the usage and always passes.
func (g *Gate) Admit(ctx context.Context, tx Querier, orgID string, delta Delta) error {
	return g.admit(ctx, tx, orgID, nil, delta)
}

// admit is Admit; database is set when the step makes a database.
func (g *Gate) admit(ctx context.Context, tx Querier, orgID string, database *NewDatabase, delta Delta) error {
	if !g.Active(ctx) || orgID == "" {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1, hashtext($2))`, OrgLockSpace, orgID); err != nil {
		return fmt.Errorf("lock org budget: %w", err)
	}
	if g.observer != nil {
		g.observer(ctx, tx, orgID)
	}
	change, err := delta(ctx)
	if err != nil {
		return err
	}
	if !growsAnything(change) {
		return nil
	}
	return g.decideGrowth(ctx, tx, orgID, database, change)
}

// decideGrowth refuses a change that grows the org past the ceiling it has now.
func (g *Gate) decideGrowth(ctx context.Context, tx Querier, orgID string, database *NewDatabase, change Size) error {
	tier, err := orgTier(ctx, tx, orgID)
	if err != nil {
		return err
	}
	ceiling, limited := g.Ceiling(tier)
	if !limited {
		return nil
	}
	services, err := OrgServices(ctx, tx, orgID)
	if err != nil {
		return err
	}
	used, err := usageOf(services)
	if err != nil {
		return err
	}
	atZero, err := g.creditUsedUp(ctx, tx, orgID)
	if err != nil {
		return err
	}
	if atZero {
		frozen, err := g.ceilingAtZero(ctx, tx, zeroOrg{id: orgID, tier: tier, services: services, used: used, budget: ceiling}, database)
		if err != nil {
			return err
		}
		refusal := decideAtZero(used, change, frozen)
		if err := markNeedsTerms(ctx, tx, orgID, refusal); err != nil {
			return err
		}
		return g.report(ctx, orgID, refusal)
	}
	return g.report(ctx, orgID, nameWaiting(Decide(used, change, ceiling), services))
}

// report passes a refusal to the hook and returns err unchanged.
func (g *Gate) report(ctx context.Context, orgID string, err error) error {
	var refusal *Refusal
	if hook := g.refused.Load(); hook != nil && *hook != nil && errors.As(err, &refusal) {
		(*hook)(ctx, orgID, refusal)
	}
	return err
}

func (g *Gate) creditUsedUp(ctx context.Context, tx Querier, orgID string) (bool, error) {
	if g.zero == nil {
		return false, nil
	}
	atZero, err := g.zero(ctx, tx, orgID)
	if err != nil {
		return false, fmt.Errorf("read org credit: %w", err)
	}
	return atZero, nil
}

// Allowance is the part of a plan's budget that is never charged; ok is false for
// a plan with no budget.
func (g *Gate) Allowance(tier string) (Size, bool) {
	plan, ok := g.plan(tier)
	if !ok {
		return Size{}, false
	}
	return Size{
		CPUMilli:    int64(plan.AllowanceCPUMilli),
		MemoryBytes: int64(plan.AllowanceMemoryMiB) << 20,
		DiskBytes:   int64(plan.AllowanceDiskGiB) << 30,
	}, true
}

// FrozenCeiling is what an org whose credit is used up may hold: the free
// allowance of CPU and memory, the plan's own service count, and no more disk
// than it holds now, since a disk cannot shrink and none may grow (EXC-866 C.5).
func (g *Gate) FrozenCeiling(tier string, used, budget Size) Size {
	allowance, ok := g.Allowance(tier)
	if !ok {
		return budget
	}
	return Size{
		CPUMilli: allowance.CPUMilli, MemoryBytes: allowance.MemoryBytes,
		DiskBytes: min(allowance.DiskBytes, used.DiskBytes), Services: budget.Services,
	}
}

// decideAtZero is Decide for an org whose credit is used up: the refusal says so.
func decideAtZero(used, change, ceiling Size) error {
	err := Decide(used, change, ceiling)
	var refusal *Refusal
	if errors.As(err, &refusal) {
		refusal.CreditExhausted = true
		refusal.NothingHeld = used.IsZero()
	}
	return err
}

// markNeedsTerms turns a credit-used-up refusal into a "accept the credit terms" one when the org's owner
// never accepted any terms: such an org can hold an empty account (an admin's entry, taken back) although
// its owner was never asked to accept them.
func markNeedsTerms(ctx context.Context, tx Querier, orgID string, err error) error {
	var refusal *Refusal
	if !errors.As(err, &refusal) {
		return nil
	}
	var accepted bool
	if qerr := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM orgs o JOIN credit_terms_acceptances t ON t.user_id = o.owner_id WHERE o.id = $1)`, orgID).Scan(&accepted); qerr != nil {
		return fmt.Errorf("read whether the owner accepted the credit terms: %w", qerr)
	}
	if !accepted {
		refusal.CreditExhausted, refusal.NeedsTerms = false, true
	}
	return nil
}

func growsAnything(s Size) bool {
	return s.CPUMilli > 0 || s.MemoryBytes > 0 || s.DiskBytes > 0 || s.Services > 0
}

func orgTier(ctx context.Context, tx Querier, orgID string) (string, error) {
	var tier string
	err := tx.QueryRowContext(ctx, `SELECT tier FROM orgs WHERE id = $1`, orgID).Scan(&tier)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read org plan: %w", err)
	}
	return tier, nil
}

// ServiceUse is one service of an org and what it reserves.
type ServiceUse struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	ProjectID string `json:"projectId"`
	Size      Size   `json:"size"`
	// Unrecorded marks a database whose size was never written down.
	Unrecorded bool `json:"unrecorded,omitempty"`
	// Waiting marks a database waiting for its deletion: it keeps its disk until it is gone.
	Waiting bool `json:"-"`
	// Status is the database's own; what it costs follows it, what room it holds does not always.
	Status string `json:"-"`
	// Databaseless marks the placeholder row of a project without a database.
	Databaseless bool `json:"-"`
	// Full is the size a serverless database's open slot left out (it bills the disk only until the slot closes);
	// the credit meter settles it from the sleep log and clears it (EXC-996).
	Full *Size `json:"full,omitempty"`
	// Ran is when a database ran in the slot, once that is not simply all of it (EXC-1479). A server that does not know
	// it bills Size and Full as before.
	Ran []Run `json:"ran,omitempty"`
}

// Run is a part of a slot in which a database was up at one size; without To it lasts to the slot's end. One that is
// Pausing is paid only if the database runs again before the slot is billed.
type Run struct {
	From        time.Time  `json:"from"`
	To          *time.Time `json:"to,omitempty"`
	CPUMilli    int64      `json:"cpuMilli"`
	MemoryBytes int64      `json:"memoryBytes"`
	Pausing     bool       `json:"pausing,omitempty"`
}

// Kinds of service an org's budget is spent on.
const (
	KindDatabase  = "database"
	KindApp       = "app"
	KindFunctions = "functions"
)

// ErrUnrecordedSize refuses growth in an org that holds a database whose size
// the budget could not read: fail closed for that org only.
var ErrUnrecordedSize = errors.New("the plan budget could not read the size of one of this organization's databases, so it cannot grow until that is fixed")

// OrgUsage sums what the org's databases, apps and functions runtimes reserve.
func OrgUsage(ctx context.Context, q Querier, orgID string) (Size, error) {
	services, err := OrgServices(ctx, q, orgID)
	if err != nil {
		return Size{}, err
	}
	return usageOf(services)
}

func usageOf(services []ServiceUse) (Size, error) {
	var total Size
	for _, service := range services {
		if service.Unrecorded {
			return total, fmt.Errorf("%w (project %s)", ErrUnrecordedSize, service.ProjectID)
		}
		total = total.Add(service.Size)
	}
	return total, nil
}

// OrgServices lists what the org's databases, apps and functions runtimes each reserve.
func OrgServices(ctx context.Context, q Querier, orgID string) ([]ServiceUse, error) {
	services, err := databaseServices(ctx, q, orgID)
	if err != nil {
		return nil, err
	}
	apps, err := appServices(ctx, q, orgID)
	return append(services, apps...), err
}

func databaseServices(ctx context.Context, q Querier, orgID string) ([]ServiceUse, error) {
	var services []ServiceUse
	databases, err := q.QueryContext(ctx, `
		SELECT project_id, project_name, tier, status, no_database, COALESCE(storage_size, ''), reserved_cpu_milli, reserved_memory_bytes, reserved_disk_bytes, reserved_copies, has_functions_runtime
		FROM database_instances WHERE org_id = $1 ORDER BY project_id`, orgID)
	if err != nil {
		return nil, fmt.Errorf("read org databases: %w", err)
	}
	defer databases.Close()
	for databases.Next() {
		var db Database
		var projectID, name, tier, storageSize string
		var hasRuntime, noDatabase bool
		if err := databases.Scan(&projectID, &name, &tier, &db.Status, &noDatabase, &storageSize, &db.PerCopy.CPUMilli, &db.PerCopy.MemoryBytes, &db.PerCopy.DiskBytes, &db.Copies, &hasRuntime); err != nil {
			return nil, fmt.Errorf("scan org database: %w", err)
		}
		if disk, err := ParseBytes(storageSize); err == nil && storageSize != "" {
			db.PerCopy.DiskBytes = disk
		}
		unrecorded := db.Copies == 0 && !noDatabase && db.Status != string(domain.StatusDeleting)
		services = append(services, ServiceUse{Kind: KindDatabase, Name: name, ProjectID: projectID, Size: ReservedDatabase(db), Unrecorded: unrecorded,
			Waiting: db.Status == string(domain.StatusPendingDeletion), Status: db.Status, Databaseless: noDatabase})
		// A project waiting for its deletion is stopped, runtime included: it keeps its disk, not its CPU (EXC-1059).
		if hasRuntime && db.Status != string(domain.StatusPendingDeletion) {
			services = append(services, ServiceUse{Kind: KindFunctions, Name: name, ProjectID: projectID, Size: ReservedFunctions(tier)})
		}
	}
	return services, databases.Err()
}

func appServices(ctx context.Context, q Querier, orgID string) ([]ServiceUse, error) {
	var services []ServiceUse
	apps, err := q.QueryContext(ctx, `
		SELECT a.project_id, a.doc,
		       EXISTS (SELECT 1 FROM app_deploys r WHERE r.project_id = a.project_id AND r.app_id = a.id AND r.status IN ('pending', 'rolling')),
		       `+AppDisplayName+`
		FROM `+OrgAppsFrom+` `+AppDisplayJoins+` WHERE `+AppOrgID+` = $1 ORDER BY a.project_id, a.id`, orgID)
	if err != nil {
		return nil, fmt.Errorf("read org apps: %w", err)
	}
	defer apps.Close()
	for apps.Next() {
		var projectID, name string
		var doc []byte
		var deploying bool
		if err := apps.Scan(&projectID, &doc, &deploying, &name); err != nil {
			return nil, fmt.Errorf("scan org app: %w", err)
		}
		size, err := ReservedAppNow(doc, deploying)
		if err != nil {
			return nil, err
		}
		services = append(services, ServiceUse{Kind: KindApp, Name: name, ProjectID: projectID, Size: size})
	}
	return services, apps.Err()
}

// AppDisplayJoins and AppDisplayName, over the alias a for apps, give what a person is shown for an app: its
// name, or for a pull request preview's hidden app "preview of <app> #<number>", never its raw address (EXC-660).
const (
	AppDisplayJoins = `LEFT JOIN apps pa ON pa.project_id = a.project_id AND pa.id = a.preview_of
		LEFT JOIN app_previews pp ON pp.project_id = a.project_id AND a.preview_of IS NOT NULL AND pp.id = substr(a.id, 4)`
	AppDisplayName = `CASE WHEN a.preview_of IS NULL THEN a.name
		ELSE 'preview of ' || COALESCE(pa.name, 'an app') || COALESCE(' #' || pp.number, '') END`
)

// Report is what the Studio shows of an org's plan budget: the plan's ceiling,
// what each service holds, and what is left. With the budget off it is empty.
type Report struct {
	Enabled  bool         `json:"enabled"`
	Plan     string       `json:"plan"`
	Budget   Size         `json:"budget"`
	Used     Size         `json:"used"`
	Left     Size         `json:"left"`
	Services []ServiceUse `json:"services"`
}

// Report reads the org's budget for display. A plan with no ceiling reports its
// usage and no limit.
func (g *Gate) Report(ctx context.Context, q Querier, orgID string) (Report, error) {
	if !g.Active(ctx) {
		return Report{Services: []ServiceUse{}}, nil
	}
	tier, err := orgTier(ctx, q, orgID)
	if err != nil {
		return Report{}, err
	}
	services, err := OrgServices(ctx, q, orgID)
	if err != nil {
		return Report{}, err
	}
	report := Report{Enabled: true, Plan: tier, Services: services}
	if report.Services == nil {
		report.Services = []ServiceUse{}
	}
	for _, service := range services {
		report.Used = report.Used.Add(service.Size)
	}
	if ceiling, limited := g.Ceiling(tier); limited {
		atZero, err := g.creditUsedUp(ctx, q, orgID)
		if err != nil {
			return Report{}, err
		}
		if atZero {
			if ceiling, err = g.reportAtZero(ctx, q, zeroOrg{id: orgID, tier: tier, services: services, used: report.Used, budget: ceiling}); err != nil {
				return Report{}, err
			}
		}
		report.Budget, report.Left = ceiling, ceiling.Sub(report.Used)
	}
	return report, nil
}

// ReservedAppNow is what an app holds now. An app with a deploy in flight holds
// what it will run at, so the deploy's own row is what the next admission sees.
func ReservedAppNow(doc []byte, deploying bool) (Size, error) {
	if deploying {
		return ReservedAppAs(doc, runningStatus)
	}
	return ReservedApp(doc)
}

// runningStatus is the app status of a converged rollout (apphost.StatusRunning).
const runningStatus = string(domain.StatusActive)

// CreditUsedUp says whether an org on a metered plan (FREE or STANDARD) holds a
// credit account with nothing left in it (EXC-866 C.5: at $0 every such org's
// ceiling drops to its plan's allowance). An org with no account has no credit to
// run out, and a plan the meter does not charge (ENTERPRISE) is never at zero.
func CreditUsedUp(ctx context.Context, q Querier, orgID string) (bool, error) {
	var usedUp bool
	err := q.QueryRowContext(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM credit_accounts a JOIN orgs o ON o.id = a.org_id
			WHERE a.org_id = $1 AND a.balance_micros <= 0 AND upper(o.tier) IN ($2, $3))`, orgID, string(domain.Free), string(domain.Standard)).Scan(&usedUp)
	if err != nil {
		return false, fmt.Errorf("read whether the credit is used up: %w", err)
	}
	return usedUp, nil
}
