package handler

import (
	"context"
	"log"
	"net/http"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
)

// Verification and password-reset mails allowed in 24 hours, each kind counted
// apart. Free projects stop below the platform's limit, which leaves paid
// projects room; past it every project still gets the floor.
const (
	confirmMailPerDayFree = 100
	confirmMailPerDayPaid = 500
	confirmMailOrgPaid    = 1000
	confirmMailFloor      = 10

	verifyMailPlatformFree = 700
	verifyMailPlatform     = 1000
	resetMailPlatformFree  = 300
	resetMailPlatform      = 500
)

// confirmMailRefused answers a mail for a project the relay cannot speak for.
const confirmMailRefused = "account mail is not enabled"

// giveBackTimeout bounds freeing the place of a mail that was not sent.
const giveBackTimeout = 5 * time.Second

// MailLimitAlerts tells the project's members and staff about the daily limits.
type MailLimitAlerts interface {
	ProjectLimitReached(ctx context.Context, limit domain.MailLimit)
	// PlatformLimitReached tells staff, and the project when one is named.
	PlatformLimitReached(ctx context.Context, limit domain.MailLimit)
	ProjectRecovered(ctx context.Context, kind, projectID string)
	PlatformRecovered(ctx context.Context, kind string)
}

func confirmMailLimitsFor(template string, paid bool) domain.ConfirmMailLimits {
	// A Free organisation's projects together get what one project does.
	limits := domain.ConfirmMailLimits{Kind: domain.MailVerify, Paid: paid, Floor: confirmMailFloor,
		PerProject: confirmMailPerDayFree, PerOrg: confirmMailPerDayFree, Platform: verifyMailPlatformFree}
	if template == emailTemplateReset {
		limits.Kind, limits.Platform = domain.MailReset, resetMailPlatformFree
	}
	if !paid {
		return limits
	}
	limits.PerProject, limits.PerOrg, limits.Platform = confirmMailPerDayPaid, confirmMailOrgPaid, verifyMailPlatform
	if template == emailTemplateReset {
		limits.Platform = resetMailPlatform
	}
	return limits
}

// confirmMessage renders a verification or password-reset mail named for its
// project, within the daily limits; otherwise it answers itself. giveBack frees
// the mail's place when it is not sent. These go out whatever sign-in methods
// the project has. The platform's own account mails do not come through here.
func (h *InternalEmailHandler) confirmMessage(ctx context.Context, w http.ResponseWriter, req internalEmailRequest) (msg email.Message, giveBack func(), ok bool) {
	if h.signInMail == nil {
		httpError(w, confirmMailRefused, http.StatusForbidden)
		return msg, nil, false
	}
	project, err := h.signInMail.SignInMailProject(ctx, req.ProjectID)
	if err != nil {
		httpError(w, "project settings unavailable", http.StatusServiceUnavailable)
		return msg, nil, false
	}
	if !project.Exists {
		httpError(w, confirmMailRefused, http.StatusForbidden)
		return msg, nil, false
	}
	project.Name = email.PlainProjectName(project.Name)
	msg, template, err := buildInternalEmail(req, project)
	if err != nil {
		httpError(w, "invalid mail data", http.StatusBadRequest)
		return msg, nil, false
	}
	limits := confirmMailLimitsFor(template, project.Paid)
	take, err := h.signInMail.TakeConfirmMail(ctx, req.ProjectID, limits)
	if err != nil {
		httpError(w, "account mail budget unavailable", http.StatusServiceUnavailable)
		return msg, nil, false
	}
	h.tellMailLimits(context.WithoutCancel(ctx), req.ProjectID, limits, take)
	if !take.Taken {
		log.Printf("WARN: %s mail budget spent for %s (platform=%t)", limits.Kind, safeLog(req.ProjectID), take.PlatformSpent)
		httpError(w, "account mail budget spent for today", http.StatusTooManyRequests)
		return msg, nil, false
	}
	return msg, func() { h.giveBackConfirmMail(context.WithoutCancel(ctx), take.ID) }, true
}

func (h *InternalEmailHandler) giveBackConfirmMail(ctx context.Context, id int64) {
	ctx, cancel := context.WithTimeout(ctx, giveBackTimeout)
	defer cancel()
	if err := h.signInMail.ReturnConfirmMail(ctx, id); err != nil {
		log.Printf("WARN: an unsent mail still counts against its budget: %v", err)
	}
}

// tellMailLimits raises an alert when a limit is reached, and closes it once
// use is back to half of it, so one busy day is one alert.
func (h *InternalEmailHandler) tellMailLimits(ctx context.Context, projectID string, limits domain.ConfirmMailLimits, take domain.ConfirmMailTake) {
	limit := domain.MailLimit{Kind: limits.Kind, ProjectID: projectID, Limit: limits.PerProject, Paid: limits.Paid}
	switch {
	case h.mailAlerts == nil:
	case take.PlatformSpent:
		limit.Limit = limits.Platform
		if take.Taken {
			limit.ProjectID = ""
		}
		h.mailAlerts.PlatformLimitReached(ctx, limit)
	case !take.Taken:
		if take.OrgSpent {
			limit.Limit, limit.Organisation = limits.PerOrg, true
		}
		h.mailAlerts.ProjectLimitReached(ctx, limit)
	default:
		if take.Used <= limits.PerProject/2 {
			h.mailAlerts.ProjectRecovered(ctx, limits.Kind, projectID)
		}
		if take.PlatformUsed <= freeShare(limits.Kind)/2 {
			h.mailAlerts.PlatformRecovered(ctx, limits.Kind)
		}
	}
}

func freeShare(kind string) int {
	if kind == domain.MailReset {
		return resetMailPlatformFree
	}
	return verifyMailPlatformFree
}
