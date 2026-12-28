package email

import (
	"errors"
	"strings"
	"time"
	"unicode"
)

// AccountDeletionData populates the mails of a Studio account's deletion and
// of an org's ownership transfer (EXC-989).
type AccountDeletionData struct {
	// UserEmail is the recipient: the account holder, or an org owner for the team and transfer mails.
	UserEmail   string
	ProductName string
	DueAt       time.Time
	CancelURL   string
	ConfirmURL  string
	ExpiresMin  int
	// DeleteNow makes the confirm mail say there is no wait and that the backups go too.
	DeleteNow bool
	// OrgName and MemberEmail name the org and the other person in the team and transfer mails.
	OrgName     string
	MemberEmail string
	Keys        []string
	// StuckProjects and StuckOrgs name, in the holder's own words, what keeps a delete-now from finishing.
	StuckProjects []string
	StuckOrgs     []string
	// Filled by the builder.
	Due string
}

var (
	errAccountDeletionMail = errors.New("account deletion mail needs a plain address")
	errAccountDeletionLink = errors.New("account deletion mail needs an http(s) link")
)

const accountDeleteHTMLOpen = `<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><title>{{.ProductName}} account</title></head>
<body style="font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Helvetica,Arial,sans-serif;color:#111827;">
<div style="max-width:560px;margin:24px auto;padding:0 16px;">
<div style="font-weight:700;font-size:20px;color:#7c3aed;">{{.ProductName}}</div>
`

const accountDeleteHTMLClose = `</div></body></html>`

const deletionRequestedHTML = accountDeleteHTMLOpen + `<p>Your {{.ProductName}} account ({{.UserEmail}}) is scheduled for deletion on {{.Due}}.</p>
<p>You have been signed out everywhere, and your personal access tokens, SSH keys, S3 keys, site deploy tokens and the service account keys you made no longer work. Projects of organizations you own alone are stopped and will be deleted with the account.</p>
<p>Changed your mind? <a href="{{.CancelURL}}">Cancel the deletion</a> before {{.Due}}. Your account and projects come back; you then sign in again and make new keys. Paused databases and apps do not start by themselves: open the project, press Resume database, then start the apps that were running with one button. A project without a database has only the button.</p>
<p style="font-size:12px;word-break:break-all;">{{.CancelURL}}</p>
<p>Want it gone now instead of waiting? The same page lets you <a href="{{.CancelURL}}">delete everything now</a>. That cannot be undone.</p>
<p>If you did not ask for this, use the link now and change your password.</p>
` + accountDeleteHTMLClose

const deletionRequestedText = `Your {{.ProductName}} account ({{.UserEmail}}) is scheduled for deletion on {{.Due}}.

You have been signed out everywhere, and your personal access tokens, SSH keys, S3 keys, site deploy tokens and the service account keys you made no longer work. Projects of organizations you own alone are stopped and will be deleted with the account.

Changed your mind? Cancel the deletion before {{.Due}}. Your account and projects come back; you then sign in again and make new keys. Paused databases and apps do not start by themselves: open the project, press Resume database, then start the apps that were running with one button. A project without a database has only the button. The link to cancel:
{{.CancelURL}}

Want it gone now instead of waiting? The same page lets you delete everything now. That cannot be undone.

If you did not ask for this, use the link now and change your password.
`

const deletionConfirmHTML = accountDeleteHTMLOpen + `<p>Someone signed in to your {{.ProductName}} account ({{.UserEmail}}) asked to delete it{{if .DeleteNow}} now, without waiting for the 7 days. Your account, your projects and their backups are removed for good and cannot be brought back{{end}}.</p>
<p><a href="{{.ConfirmURL}}">Confirm the deletion</a> within {{.ExpiresMin}} minutes, in the browser where you are signed in. Until then nothing changes.</p>
<p style="font-size:12px;word-break:break-all;">{{.ConfirmURL}}</p>
<p>If you did not ask for this, do not use the link, and check who can sign in to your account.</p>
` + accountDeleteHTMLClose

const deletionConfirmText = `Someone signed in to your {{.ProductName}} account ({{.UserEmail}}) asked to delete it{{if .DeleteNow}} now, without waiting for the 7 days. Your account, your projects and their backups are removed for good and cannot be brought back{{end}}.

Confirm the deletion within {{.ExpiresMin}} minutes, in the browser where you are signed in. Until then nothing changes:
{{.ConfirmURL}}

If you did not ask for this, do not use the link, and check who can sign in to your account.
`

const deletionNowConfirmHTML = accountDeleteHTMLOpen + `<p>Someone asked to delete your {{.ProductName}} account ({{.UserEmail}}) now, without waiting for the 7 days.</p>
<p><a href="{{.ConfirmURL}}">Delete the account now</a> within {{.ExpiresMin}} minutes. Your account, your projects and their backups are removed for good and cannot be brought back.</p>
<p style="font-size:12px;word-break:break-all;">{{.ConfirmURL}}</p>
<p>If you did not ask for this, do not use the link. You can still cancel the deletion with the link in the earlier mail.</p>
` + accountDeleteHTMLClose

const deletionNowConfirmText = `Someone asked to delete your {{.ProductName}} account ({{.UserEmail}}) now, without waiting for the 7 days.

Delete the account now within {{.ExpiresMin}} minutes. Your account, your projects and their backups are removed for good and cannot be brought back:
{{.ConfirmURL}}

If you did not ask for this, do not use the link. You can still cancel the deletion with the link in the earlier mail.
`

const accountDeletedHTML = accountDeleteHTMLOpen + `<p>Your {{.ProductName}} account ({{.UserEmail}}) and the organizations you owned alone have been deleted.</p>
<p>You can sign up again with this address at any time; it will be a new account.</p>
` + accountDeleteHTMLClose

const accountDeletedText = `Your {{.ProductName}} account ({{.UserEmail}}) and the organizations you owned alone have been deleted.

You can sign up again with this address at any time; it will be a new account.
`

const teamKeysHTML = accountDeleteHTMLOpen + `<p>{{.MemberEmail}} asked to delete their {{.ProductName}} account. The keys they made for {{.OrgName}} were revoked and no longer work:</p>
<ul>{{range .Keys}}<li>{{.}}</li>{{end}}</ul>
<p>If anything of yours used one of them, make a new key and update it.</p>
` + accountDeleteHTMLClose

const teamKeysText = `{{.MemberEmail}} asked to delete their {{.ProductName}} account. The keys they made for {{.OrgName}} were revoked and no longer work:
{{range .Keys}}
- {{.}}{{end}}

If anything of yours used one of them, make a new key and update it.
`

const ownershipHTML = accountDeleteHTMLOpen + `<p>{{.OrgName}} on {{.ProductName}} was handed over: {{.MemberEmail}} is now its accountable owner. This mail went to {{.UserEmail}}.</p>
<p>If this was not expected, contact the other owners of {{.OrgName}}.</p>
` + accountDeleteHTMLClose

const ownershipText = `{{.OrgName}} on {{.ProductName}} was handed over: {{.MemberEmail}} is now its accountable owner. This mail went to {{.UserEmail}}.

If this was not expected, contact the other owners of {{.OrgName}}.
`

func prepareAccountDeletionMail(d AccountDeletionData) (AccountDeletionData, error) {
	if !plainAddress(d.UserEmail) {
		return d, errAccountDeletionMail
	}
	d.ProductName, _ = signInDefaults(d.ProductName, 0)
	d.OrgName = oneLine(d.OrgName)
	d.Due = d.DueAt.UTC().Format("2 January 2006")
	return d, nil
}

// oneLine drops control characters, so text a user chose cannot break a subject line.
func oneLine(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, text)
}

// BuildAccountDeletionRequestedEmail renders the cancel link mailed when a deletion is recorded.
func BuildAccountDeletionRequestedEmail(d AccountDeletionData) (Message, error) {
	d, err := prepareAccountDeletionMail(d)
	if err != nil {
		return Message{}, err
	}
	if siteHost(d.CancelURL) == "" {
		return Message{}, errAccountDeletionLink
	}
	subject := "Your " + d.ProductName + " account will be deleted on " + d.Due
	return renderSignIn(deletionRequestedHTML, deletionRequestedText, subject, "account_delete_requested", d.ProductName, d)
}

// BuildAccountDeletionConfirmEmail renders the link an account with no password confirms its deletion with.
func BuildAccountDeletionConfirmEmail(d AccountDeletionData) (Message, error) {
	d, err := prepareAccountDeletionMail(d)
	if err != nil {
		return Message{}, err
	}
	if siteHost(d.ConfirmURL) == "" || d.ExpiresMin <= 0 {
		return Message{}, errAccountDeletionLink
	}
	subject := "Confirm the deletion of your " + d.ProductName + accountSuffix
	if d.DeleteNow {
		subject = "Confirm that you want your " + d.ProductName + accountSuffix + " deleted now"
	}
	return renderSignIn(deletionConfirmHTML, deletionConfirmText, subject, "account_delete_confirm", d.ProductName, d)
}

// BuildAccountDeleteNowConfirmEmail renders the link an account with no password deletes itself now with, during its grace.
func BuildAccountDeleteNowConfirmEmail(d AccountDeletionData) (Message, error) {
	d, err := prepareAccountDeletionMail(d)
	if err != nil {
		return Message{}, err
	}
	if siteHost(d.ConfirmURL) == "" || d.ExpiresMin <= 0 {
		return Message{}, errAccountDeletionLink
	}
	return renderSignIn(deletionNowConfirmHTML, deletionNowConfirmText, "Confirm that you want your "+d.ProductName+accountSuffix+" deleted now", "account_delete_now_confirm", d.ProductName, d)
}

// BuildAccountDeletedEmail renders the final notice once the account is gone.
func BuildAccountDeletedEmail(d AccountDeletionData) (Message, error) {
	d, err := prepareAccountDeletionMail(d)
	if err != nil {
		return Message{}, err
	}
	return renderSignIn(accountDeletedHTML, accountDeletedText, "Your "+d.ProductName+" account has been deleted", "account_deleted", d.ProductName, d)
}

// BuildTeamKeysRevokedEmail tells another owner of an org which of its keys a deletion revoked.
func BuildTeamKeysRevokedEmail(d AccountDeletionData) (Message, error) {
	d, err := prepareAccountDeletionMail(d)
	if err != nil {
		return Message{}, err
	}
	subject := "Keys for " + d.OrgName + " on " + d.ProductName + " were revoked"
	return renderSignIn(teamKeysHTML, teamKeysText, subject, "account_delete_team_keys", d.ProductName, d)
}

// BuildOwnershipTransferredEmail tells each side of a transfer that the org changed hands.
func BuildOwnershipTransferredEmail(d AccountDeletionData) (Message, error) {
	d, err := prepareAccountDeletionMail(d)
	if err != nil {
		return Message{}, err
	}
	subject := "Ownership of " + d.OrgName + " on " + d.ProductName + " was transferred"
	return renderSignIn(ownershipHTML, ownershipText, subject, "org_ownership_transferred", d.ProductName, d)
}
