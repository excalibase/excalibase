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
	ctx, cancel := context.WithTimeout(ctx, adminMailTimeout)
	defer cancel()
	owners, err := membership.OwnerRecipients(ctx, m.members, inst.OrgID, m.owners)
	if err != nil {
		log.Printf("crash stop mail: list owners of org %s: %v", inst.OrgID, err)
		return
	}
	if len(owners) == 0 {
		log.Printf("crash stop mail: org %s has no owner with an address", inst.OrgID)
		return
	}
	msg := email.Message{
		To: owners, From: m.from, FromName: m.fromName,
		Subject:  fmt.Sprintf("Your app %q was stopped: it kept crashing", app.Name),
		TextBody: m.body(inst, app, suspension),
		Tags:     map[string]string{"kind": "crash-loop-stop"},
	}
	if _, err := m.sender.Send(ctx, msg); err != nil {
		log.Printf("crash stop mail: send for app %s/%s: %v", app.ProjectID, app.ID, err)
	}
}

func (m *CrashStopMail) body(inst *domain.DatabaseInstance, app *apphost.App, suspension *apphost.Suspension) string {
	project := inst.ProjectName
	if project == "" {
		project = inst.ProjectID
	}
	text := fmt.Sprintf("Your app %q in project %q was stopped at %s: it kept crashing (%d restarts in the last hour).\n\n"+
		"It stays stopped until you start it again. Check its logs, fix the crash, then press Start again.\n",
		app.Name, project, time.Now().UTC().Format("2006-01-02 15:04 UTC"), suspension.Restarts)
	if m.studioURL != "" {
		text += fmt.Sprintf("\n%s/project/%s/containers/%s\n", m.studioURL, app.ProjectID, app.ID)
	}
	return text
}
