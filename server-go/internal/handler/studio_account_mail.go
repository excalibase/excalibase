package handler

import (
	"context"
	"log"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
)

// Studio pages the account mails link to (EXC-988). Tokens ride in the
// fragment, which browsers send to no server and keep out of Referer headers
// and access logs; the page reads it and posts it.
const (
	studioEmailConfirmPath = "/account/email-change/confirm"
	studioEmailRevertPath  = "/email-change/revert"
	studioForgotPath       = "/forgot-password"
	studioSecurityPath     = "/account/security"
)

// StudioAccountMailer sends the mails about a Studio account's own password
// and address. Every send runs after the answer is written, so the answer
// never depends on what was mailed.
type StudioAccountMailer struct {
	sender      email.Sender
	studioURL   string
	productName string
	run         func(func())
}

func NewStudioAccountMailer(sender email.Sender, studioURL, productName string) *StudioAccountMailer {
	return &StudioAccountMailer{sender: sender, studioURL: strings.TrimRight(studioURL, "/"), productName: productName,
		run: func(send func()) { go send() }}
}

// Available says whether links can be mailed: a real sender and a Studio origin to link to.
func (m *StudioAccountMailer) Available() bool {
	return m != nil && email.Configured(m.sender) && httpOrigin(m.studioURL)
}

func httpOrigin(origin string) bool {
	parsed, err := url.Parse(origin)
	return err == nil && (parsed.Scheme == "https" || parsed.Scheme == "http") && parsed.Host != ""
}

func (m *StudioAccountMailer) link(path, token string) string {
	return m.studioURL + path + "#" + url.Values{sshKeyTokenParam: {token}}.Encode()
}

// PasswordChanged tells the account its password was changed.
func (m *StudioAccountMailer) PasswordChanged(user *domain.User, ip string) {
	data := email.StudioAccountMailData{UserEmail: user.Email, IPAddress: ip}
	m.send("studio_password_changed", user.ID, data, email.BuildStudioPasswordChangedEmail)
}

// SignInLinked tells an existing account that a provider can now sign in to it.
func (m *StudioAccountMailer) SignInLinked(user *domain.User, provider, supportEmail string, passwordRemoved bool) {
	data := email.StudioAccountMailData{UserEmail: user.Email, Provider: provider, SupportEmail: supportEmail, PasswordRemoved: passwordRemoved,
		LinkedAt: time.Now().UTC().Format("2 January 2006, 15:04 UTC")}
	m.send("studio_sign_in_linked", user.ID, data, email.BuildStudioSignInLinkedEmail)
}

// ConfirmNewAddress mails the new address the link that confirms it.
func (m *StudioAccountMailer) ConfirmNewAddress(userID, newEmail, token string) {
	data := email.StudioAccountMailData{UserEmail: newEmail, LinkURL: m.link(studioEmailConfirmPath, token),
		ExpiresMin: int(domain.StudioEmailChangeTTL.Minutes())}
	m.send("studio_email_change_confirm", userID, data, email.BuildStudioEmailChangeConfirmEmail)
}

// AddressTaken tells an address that already has an account that a move to it was asked for.
func (m *StudioAccountMailer) AddressTaken(userID, newEmail string) {
	m.send("studio_email_change_taken", userID, email.StudioAccountMailData{UserEmail: newEmail}, email.BuildStudioEmailTakenEmail)
}

// AddressChanged tells the old address the account moved, with the link that undoes it.
func (m *StudioAccountMailer) AddressChanged(userID, oldEmail, newEmail, revertToken string) {
	data := email.StudioAccountMailData{UserEmail: oldEmail, NewEmail: newEmail, LinkURL: m.link(studioEmailRevertPath, revertToken),
		ExpiresHours: int(domain.StudioEmailRevertTTL.Hours()), CutOffHours: int(domain.StudioSessionTTL.Hours())}
	m.send("studio_email_changed", userID, data, email.BuildStudioEmailChangedEmail)
}

// Reverted tells the restored address the change was undone and a new password is needed.
func (m *StudioAccountMailer) Reverted(userID string, undone *domain.StudioEmailRevert) {
	data := email.StudioAccountMailData{UserEmail: undone.Change.OldEmail, NewEmail: undone.Change.NewEmail, LinkURL: m.studioURL + studioForgotPath,
		SecondStepRemoved: undone.SecondStepRemoved, OwnershipReturned: undone.OwnershipReturned, DatabasesRestoring: undone.DatabasesRestoring, Revoked: revokedCounts(undone), NotRevoked: notRevokedCount(undone),
		Listed: listedCounts(undone.Listed), ReviewURL: m.studioURL + studioSecurityPath}
	m.send("studio_email_reverted", userID, data, email.BuildStudioEmailRevertedEmail)
	for _, taken := range undone.OwnershipTaken {
		m.send("studio_ownership_taken_back", userID, email.StudioAccountMailData{UserEmail: taken.Email, OrgName: taken.OrgName},
			email.BuildStudioOwnershipTakenBackEmail)
	}
}

// send builds and sends one mail in the background. Failures are logged by
// kind and account only: never the link, which carries a token.
func (m *StudioAccountMailer) send(kind, userID string, data email.StudioAccountMailData, build func(email.StudioAccountMailData) (email.Message, error)) {
	if !m.Available() {
		log.Printf("ERROR: %s for %s not sent: no mail sender", kind, safeLog(userID))
		return
	}
	data.ProductName = m.productName
	m.run(func() {
		ctx, cancel := context.WithTimeout(context.Background(), backgroundMailDeadline)
		defer cancel()
		msg, err := build(data)
		if err != nil {
			log.Printf("ERROR: build %s for %s: %v", kind, safeLog(userID), err)
			return
		}
		msg.To = []string{data.UserEmail}
		messageID, err := m.sender.Send(ctx, msg)
		if err != nil {
			log.Printf("ERROR: send %s for %s: %v", kind, safeLog(userID), err)
			return
		}
		logEmailSent(kind, data.UserEmail, messageID, userID)
	})
}

// revokedCounts names each kind of credential or invite the undo took any of,
// beyond the sessions, access keys and SSH keys the mail always names.
func revokedCounts(undone *domain.StudioEmailRevert) []string {
	kinds := []struct {
		count            int
		singular, plural string
	}{
		{undone.ServiceAccountKeysRevoked, "service account key", "service account keys"},
		{undone.StorageKeysRevoked, "storage key", "storage keys"},
		{undone.DeployTokensRevoked, "site deploy token", "site deploy tokens"},
		{len(undone.SDKKeys) - undone.SDKKeysNotRevoked, "SDK key", "SDK keys"},
		{undone.InvitesDropped, "invite sent from your account recently", "invites sent from your account recently"},
		{undone.MembersRemoved, "member your account added recently", "members your account added recently"},
		{undone.LogDrainsRemoved, "log drain set up recently", "log drains set up recently"},
	}
	var named []string
	for _, kind := range kinds {
		switch {
		case kind.count == 1:
			named = append(named, "1 "+kind.singular)
		case kind.count > 1:
			named = append(named, strconv.Itoa(kind.count)+" "+kind.plural)
		}
	}
	return named
}

// listedKinds names each kind of access change an undo lists, in the order the mail names them.
var listedKinds = []struct{ kind, singular, plural string }{
	{domain.AccessChangeMemberKept, "member kept as the only owner of their org", "members kept as the only owner of their org"},
	{domain.AccessChangeOrgAccess, "role or access change", "role or access changes"},
	{domain.AccessChangeProjectMember, "project member added", "project members added"},
	{domain.AccessChangeProjectRole, "project role change", "project role changes"},
	{domain.AccessChangePolicyEdit, "policy edit", "policy edits"},
	{domain.AccessChangeServiceAccountEnabled, "service account turned on", "service accounts turned on"},
	{domain.AccessChangeServiceAccountDisabled, "service account turned off", "service accounts turned off"},
}

// listedCounts names each kind of access change the undo listed instead of rolling back, with its count.
func listedCounts(counts map[string]int) []string {
	var named []string
	for _, kind := range listedKinds {
		count := counts[kind.kind]
		switch {
		case count == 1:
			named = append(named, "1 "+kind.singular)
		case count > 1:
			named = append(named, strconv.Itoa(count)+" "+kind.plural)
		}
	}
	return named
}

// notRevokedCount names the SDK keys the auth service did not revoke, empty when it revoked every one.
func notRevokedCount(undone *domain.StudioEmailRevert) string {
	switch undone.SDKKeysNotRevoked {
	case 0:
		return ""
	case 1:
		return "1 SDK key could not be revoked yet"
	default:
		return strconv.Itoa(undone.SDKKeysNotRevoked) + " SDK keys could not be revoked yet"
	}
}
