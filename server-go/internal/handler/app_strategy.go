package handler

import (
	"fmt"
	"net/http"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/features"
)

const (
	errStrategyUnavailable = "strategy-unavailable: blue-green deploys are not available on this install"
	errCanaryUnavailable   = "strategy-unavailable: canary deploys are not available on this install"
)

// refuseStrategyUpdate checks a strategy setting only when the request changes one, so an app that saved
// blue-green while it was on can still be edited after an install switches it off.
func (h *AppHandler) refuseStrategyUpdate(r *http.Request, app *apphost.App, req appUpdateRequest, was strategySetting) string {
	strategy, standby := "", 0
	if req.DeployStrategy != nil && app.DeployStrategy != was.strategy {
		strategy = app.DeployStrategy
	}
	if req.StandbyMinutes != nil && app.StandbyMinutes != was.standbyMinutes {
		standby = app.StandbyMinutes
	}
	if req.DeployStrategy != nil || req.CanaryPercent != nil {
		if err := apphost.CanaryReachable(app); err != nil {
			return err.Error()
		}
	}
	return h.refuseStrategy(r, strategy, standby)
}

// firstProblem is the message of a failed validation, else what the install refuses, else "".
func firstProblem(invalid error, refusal func() string) string {
	if invalid != nil {
		return invalid.Error()
	}
	return refusal()
}

// strategySetting is what an app saved before an update, to tell a change from a setting sent back unchanged.
type strategySetting struct {
	strategy       string
	standbyMinutes int
}

// refuseStrategy is the reason a strategy setting cannot be saved, or "": blue-green only where the install
// can run it, and a standby only up to the platform's maximum.
func (h *AppHandler) refuseStrategy(r *http.Request, strategy string, standbyMinutes int) string {
	if strategy == apphost.StrategyBlueGreen && !features.Enabled(r.Context(), h.features, features.AppBlueGreen) {
		return errStrategyUnavailable
	}
	if strategy == apphost.StrategyCanary && !features.Enabled(r.Context(), h.features, features.AppCanary) {
		return errCanaryUnavailable
	}
	limit := h.standbyMax
	if limit <= 0 {
		limit = config.DefaultStandbyMaxMinutes
	}
	if standbyMinutes > limit {
		return fmt.Sprintf("standbyMinutes may be at most %d on this install", limit)
	}
	return ""
}

