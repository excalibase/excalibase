package handler

import (
	"context"
	"log"
	"net/http"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/email"
)

// OrgInviteMail is what one invitation mail says.
type OrgInviteMail struct {
	To, OrgName, InviterEmail, Role, Token string
}

// OrgInviteMailer mails an organization invite to the invited address. A send
// runs after the answer is written, so an invite never depends on the mail
// provider; the link in the answer stays the fallback when no mail goes out.
type OrgInviteMailer struct {
	sender      email.Sender
	studioURL   string
	productName string
	run         func(func())
}

func NewOrgInviteMailer(sender email.Sender, studioURL, productName string) *OrgInviteMailer {
	return &OrgInviteMailer{sender: sender, studioURL: strings.TrimRight(studioURL, "/"), productName: productName,
		run: func(send func()) { go send() }}
}

// Available says whether an invite can be mailed: a real sender and a Studio origin to link to.
func (m *OrgInviteMailer) Available() bool {
	return m != nil && email.Configured(m.sender) && httpOrigin(m.studioURL)
}

// Send queues one invitation mail. Failures are logged by org and never carry the link, which holds the token.
func (m *OrgInviteMailer) Send(invite OrgInviteMail) {
	if !m.Available() {
		return
	}
	data := email.OrgInviteData{
		InviterEmail: invite.InviterEmail, OrgName: invite.OrgName, Role: invite.Role,
		AcceptURL: m.studioURL + inviteLink(invite.Token), ExpiresDays: int(inviteTTL.Hours() / 24), ProductName: m.productName,
	}
	m.run(func() {
		ctx, cancel := context.WithTimeout(context.Background(), backgroundMailDeadline)
		defer cancel()
		msg, err := email.BuildOrgInviteEmail(data)
		if err != nil {
			log.Printf("ERROR: build org invite mail for %s: %v", safeLog(invite.OrgName), err)
			return
		}
		msg.To = []string{invite.To}
		messageID, err := m.sender.Send(ctx, msg)
		if err != nil {
			log.Printf("ERROR: send org invite mail for %s: %v", safeLog(invite.OrgName), err)
			return
		}
		logEmailSent("org_invite", invite.To, messageID, "")
	})
}

// SetInviteMailer makes an invite mail the invited address; limit, when set,
// caps how many invites one member can send, because each one is a mail.
func (h *OrgHandler) SetInviteMailer(mailer *OrgInviteMailer, limit func(http.Handler) http.Handler) {
	h.invites = inviteMailing{mailer: mailer, limit: limit}
}

// inviteMailing is how an org handler mails its invites: nil mailer sends none and the answer's link is the only way in.
type inviteMailing struct {
	mailer *OrgInviteMailer
	limit  func(http.Handler) http.Handler
}

// inviteLimits is the cap on invites, none on a handler without one (route tests mount a nil handler).
func (h *OrgHandler) inviteLimits() []func(http.Handler) http.Handler {
	if h == nil || h.invites.limit == nil {
		return nil
	}
	return []func(http.Handler) http.Handler{h.invites.limit}
}

// mailInvite sends the invite when mail is available and reports whether it was queued.
func (h *OrgHandler) mailInvite(r *http.Request, orgID, to, inviterEmail, role, token string) bool {
	if !h.invites.mailer.Available() {
		return false
	}
	org, err := h.orgStore.FindOrgByID(r.Context(), orgID)
	if err != nil || org == nil {
		log.Printf("ERROR: org invite mail for %s not sent: org unreadable: %v", safeLog(orgID), err)
		return false
	}
	h.invites.mailer.Send(OrgInviteMail{To: to, OrgName: org.Name, InviterEmail: inviterEmail, Role: role, Token: token})
	return true
}
