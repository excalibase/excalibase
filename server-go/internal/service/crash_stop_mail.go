package service

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/iam/membership"
)

// OrgMemberLister reads an organisation's members.
type OrgMemberLister interface{ membership.MemberLister }

// CrashStopMail tells a project's organisation owners that an app was stopped
// for crashing (EXC-839). A failure is logged and never stops the guard.
type CrashStopMail struct {
	members   OrgMemberLister
	sender    email.Sender
	from      string
	fromName  string
	studioURL string
	owners    *membership.OwnerPolicy
}

// WithOwnerPolicy makes the mail go to the holders of the owner-level policy while the policies decide.
func (m *CrashStopMail) WithOwnerPolicy(policy *membership.OwnerPolicy) *CrashStopMail {
	m.owners = policy
	return m
}

func NewCrashStopMail(members OrgMemberLister, sender email.Sender, from, fromName, studioURL string) *CrashStopMail {
	return &CrashStopMail{members: members, sender: sender, from: from, fromName: fromName, studioURL: strings.TrimRight(studioURL, "/")}
}

func (m *CrashStopMail) AppStopped(ctx context.Context, inst *domain.DatabaseInstance, app *apphost.App, suspension *apphost.Suspension) {
	m.tell(ctx, inst, app, fmt.Sprintf("Your app %q was stopped: it kept crashing", app.Name), m.body(inst, app, suspension), "crash-loop-stop")
}

// AppNotStarted says once that a release gave an app up (EXC-1441); refused: for the plan or the disk. It names no
// account: an organisation may have owners who were never suspended. An app that failed has no start button, a paused
// one has. False when the mail did not go out.
func (m *CrashStopMail) AppNotStarted(ctx context.Context, inst *domain.DatabaseInstance, app *apphost.App, refused bool) bool {
	why := "We tried for a day and it did not come up. Check its logs and its image, then deploy it again."
	if refused {
		why = "Your plan or its disk is too small for it. Change the plan or make the app smaller, then start it again."
	}
	text := fmt.Sprintf("Your app %q in project %q may run again, but it did not start.\n\n%s\n", app.Name, projectWords(inst), why)
	return m.tell(ctx, inst, app, fmt.Sprintf("Your app %q did not start", app.Name), text+m.link(app), "release-not-started")
}

func (m *CrashStopMail) tell(ctx context.Context, inst *domain.DatabaseInstance, app *apphost.App, subject, text, kind string) (sent bool) {
	ctx, cancel := context.WithTimeout(ctx, adminMailTimeout)
	defer cancel()
	owners, err := membership.OwnerRecipients(ctx, m.members, inst.OrgID, m.owners)
	if err != nil {
		log.Printf("ERROR: app mail %s: list owners of org %s: %v", kind, inst.OrgID, err)
		return false
	}
	if len(owners) == 0 {
		log.Printf("app mail %s: org %s has no owner with an address", kind, inst.OrgID)
		return false
	}
	msg := email.Message{To: owners, From: m.from, FromName: m.fromName, Subject: subject, TextBody: text, Tags: map[string]string{"kind": kind}}
	if _, err := m.sender.Send(ctx, msg); err != nil {
		log.Printf("ERROR: app mail %s: send for app %s/%s: %v", kind, app.ProjectID, app.ID, err)
		return false
	}
	return true
}

func projectWords(inst *domain.DatabaseInstance) string {
	if inst.ProjectName == "" {
		return inst.ProjectID
	}
	return inst.ProjectName
}

func (m *CrashStopMail) link(app *apphost.App) string {
	if m.studioURL == "" {
		return ""
	}
	return fmt.Sprintf("\n%s/project/%s/containers/%s\n", m.studioURL, app.ProjectID, app.ID)
}

func (m *CrashStopMail) body(inst *domain.DatabaseInstance, app *apphost.App, suspension *apphost.Suspension) string {
	return fmt.Sprintf("Your app %q in project %q was stopped at %s: it kept crashing (%d restarts in the last hour).\n\n"+
		"It stays stopped until you start it again. Check its logs, fix the crash, then press Start again.\n",
		app.Name, projectWords(inst), time.Now().UTC().Format("2006-01-02 15:04 UTC"), suspension.Restarts) + m.link(app)
}
