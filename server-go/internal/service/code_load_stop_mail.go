package service

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/behaviour"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/iam/membership"
)

// ProjectOrgs finds the organisation and name of a project.
type ProjectOrgs interface {
	ProjectSubject(ctx context.Context, projectID string) (behaviour.Subject, bool, error)
}

// CodeLoadStopMail tells a project's organisation owners that an app was
// stopped because its environment loads code from outside its image (EXC-844).
// It sends only while the suspension-mail flag is on; the Studio banner on the
// app shows the same reason either way. A failure is logged and never stops the reconcile.
type CodeLoadStopMail struct {
	members   OrgMemberLister
	orgs      ProjectOrgs
	sender    email.Sender
	cfg       SuspensionMailConfig
	studioURL string
	enabled   func(context.Context) bool
	contact   *SuspensionMail
	policy    *membership.OwnerPolicy
}

// WithOwnerPolicy makes the mail go to the holders of the owner-level policy while the policies decide.
func (m *CodeLoadStopMail) WithOwnerPolicy(policy *membership.OwnerPolicy) *CodeLoadStopMail {
	m.policy = policy
	return m
}

func NewCodeLoadStopMail(members OrgMemberLister, orgs ProjectOrgs, sender email.Sender, cfg SuspensionMailConfig, studioURL string, enabled func(context.Context) bool) *CodeLoadStopMail {
	return &CodeLoadStopMail{
		members: members, orgs: orgs, sender: sender, cfg: cfg, studioURL: strings.TrimRight(studioURL, "/"),
		enabled: enabled, contact: &SuspensionMail{cfg: cfg},
	}
}

// AppStoppedForCode mails the owners of the app's organisation.
func (m *CodeLoadStopMail) AppStoppedForCode(ctx context.Context, app *apphost.App, variables []string) {
	if m.enabled != nil && !m.enabled(ctx) {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, adminMailTimeout)
	defer cancel()
	subject, found, err := m.orgs.ProjectSubject(ctx, app.ProjectID)
	if err != nil || !found {
		log.Printf("code-load stop mail: project %s: found=%v err=%v", app.ProjectID, found, err)
		return
	}
	owners := m.owners(ctx, subject.OrgID)
	if len(owners) == 0 {
		log.Printf("code-load stop mail: org %s has no owner with an address", subject.OrgID)
		return
	}
	msg := email.Message{
		To: owners, From: m.cfg.From, FromName: m.cfg.FromName, ReplyTo: m.cfg.SupportEmail,
		Subject:  fmt.Sprintf("Your app %q was stopped: it loads code from outside its image", cleanName(app.Name)),
		TextBody: m.body(app, subject.ProjectName, variables),
		Tags:     map[string]string{"kind": "code-load-stop"},
	}
	if _, err := m.sender.Send(ctx, msg); err != nil {
		log.Printf("code-load stop mail: send for app %s/%s: %v", app.ProjectID, app.ID, err)
	}
}

func (m *CodeLoadStopMail) owners(ctx context.Context, orgID string) []string {
	owners, err := membership.OwnerRecipients(ctx, m.members, orgID, m.policy)
	if err != nil {
		log.Printf("code-load stop mail: list owners of org %s: %v", orgID, err)
		return nil
	}
	return owners
}

func (m *CodeLoadStopMail) body(app *apphost.App, project string, variables []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Hello,\n\nWhat we did\nWe stopped your app %q", cleanName(app.Name))
	if project != "" {
		fmt.Fprintf(&b, " in project %q", cleanName(project))
	}
	b.WriteString(". It stays stopped, and starting it again is refused, until the cause is removed.\n")
	fmt.Fprintf(&b, "\nWhy\nThe app's settings make it load code from outside its image (%s). "+
		"That lets code we cannot see run in your app, and it is how apps get hijacked, so we do not allow it.\n", strings.Join(variables, ", "))
	b.WriteString("\nHow to get unblocked\nRemove those settings from the app and deploy it again. If you need them for a legitimate reason, ")
	b.WriteString(strings.ToLower(supportTicketAsk[:1]) + supportTicketAsk[1:] + m.contact.supportContact() + " We will review it.\n")
	if m.studioURL != "" {
		fmt.Fprintf(&b, "\n%s/project/%s/containers/%s\n", m.studioURL, app.ProjectID, app.ID)
	}
	b.WriteString(mailSignOff)
	return b.String()
}
