package handler

import (
	"context"
	"github.com/excalibase/provisioning-poc/internal/overbreak"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/service"
)

const (
	rolePlatformAdmin = "platform_admin"
	createWindow      = time.Hour
	errCreateBudget   = "too many attempts to create projects or databases in the last hour; try again later"
	// errCreateCountDown answers for a count that cannot be read.
	errCreateCountDown = "the create limit cannot be checked right now; try again in a moment"
)

// CreateBudget limits how many creates of projects and databases are attempted per hour (EXC-1131), per person and per org.
// It is spent after the caller's right to create in the org is checked, so an outsider cannot use an org's up.
type CreateBudget struct {
	perUser, perOrg *ratelimit.Limiter
	// firstDatabase holds one entry per project: the database that directly follows its own project.
	firstDatabase *ratelimit.Limiter
	now           func() time.Time
}

// NewCreateBudget counts in counter, so every server copy spends one budget.
func NewCreateBudget(counter ratelimit.Counter, perUser, perOrg int) *CreateBudget {
	return &CreateBudget{
		perUser: ratelimit.NewLimiter(counter, "create-user", perUser, createWindow),
		perOrg:  ratelimit.NewLimiter(counter, "create-org", perOrg, createWindow),
		// Longer than a project stays new, so no project is ever new and forgotten.
		firstDatabase: ratelimit.NewLimiter(counter, "create-first-database", 1, 2*createWindow),
		now:           time.Now,
	}
}

// Allow spends one attempt, or answers the request itself and reports false. Platform admins are not counted,
// and a budget that cannot be read refuses. A nil budget allows.
func (b *CreateBudget) Allow(w http.ResponseWriter, r *http.Request, orgID string) bool {
	user := auth.GetUser(r.Context())
	if b == nil || (user != nil && user.Role == rolePlatformAdmin) {
		return true
	}
	var spent ratelimit.Result
	if user != nil {
		var ok bool
		if spent, ok = takeCreate(w, r, b.perUser, user.ID); !ok {
			return false
		}
	}
	if orgID == "" {
		return true
	}
	if _, ok := takeCreate(w, r, b.perOrg, orgID); !ok {
		if user != nil {
			// The org's refusal is not the person's attempt; a failed refund only leaves them one short.
			if err := b.perUser.Refund(r.Context(), user.ID, spent); err != nil {
				log.Printf("WARNING: refund a create attempt: %v", err)
			}
		}
		return false
	}
	return true
}

// AllowDatabase is Allow for a database added to a project. The first one of an empty project made within the last
// hour is part of the create that made the project, which was counted: a refusal between the two would leave an empty
// project holding a plan slot. Every later attempt is counted. notStarted gives the exemption back to a request that
// was refused before anything was built.
func (b *CreateBudget) AllowDatabase(w http.ResponseWriter, r *http.Request, project *domain.Project, empty bool) (notStarted func(), ok bool) {
	if b != nil && empty && b.now().Sub(project.CreatedAt) < createWindow {
		// A counter that cannot be read falls through to Allow, which refuses.
		if taken, err := b.firstDatabase.Take(r.Context(), project.ID); err == nil && taken.Allowed {
			return func() {
				if err := b.firstDatabase.Refund(context.WithoutCancel(r.Context()), project.ID, taken); err != nil {
					log.Printf("WARNING: give back a project's first database: %v", err)
				}
			}, true
		}
	}
	nothingToGiveBack := func() { /* no first database was taken */ }
	return nothingToGiveBack, b.Allow(w, r, project.OrgID)
}

func takeCreate(w http.ResponseWriter, r *http.Request, limiter *ratelimit.Limiter, key string) (ratelimit.Result, bool) {
	taken, err := limiter.Take(r.Context(), key)
	if err != nil {
		log.Printf("ERROR: create limit counter unavailable, refusing: %v", err)
		w.Header().Set(headerRetryAfter, "5")
		httpError(w, errCreateCountDown, http.StatusServiceUnavailable)
		return taken, false
	}
	if !taken.Allowed {
		w.Header().Set(headerRetryAfter, strconv.Itoa(int(limiter.RetryAfter(taken, time.Now())/time.Second)))
		httpError(w, errCreateBudget, http.StatusTooManyRequests)
		return taken, false
	}
	return taken, true
}

// SetCreateBudget limits how often projects and databases are created.
func (h *ProvisioningHandler) SetCreateBudget(budget *CreateBudget) { h.creates = budget }

// allowCreateFor spends the create budget for building on an existing project, against the org that owns it.
func (h *ProvisioningHandler) allowCreateFor(w http.ResponseWriter, r *http.Request, projectID string) bool {
	if h.creates == nil {
		return true
	}
	inst, err := h.svc.GetInstance(projectID)
	if err != nil {
		overbreak.NothingRan(w)
		writeReadRefusal(w, err, http.StatusNotFound, errProjectNotFound, service.ErrProjectNotFound)
		return false
	}
	return h.creates.Allow(w, r, inst.OrgID)
}

// SetCreateBudget limits how often a held backup is restored into a new database.
func (h *RetainedBackupsHandler) SetCreateBudget(budget *CreateBudget) { h.creates = budget }
