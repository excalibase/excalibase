package email

import (
	"errors"
	"net/url"
)

// StudioAccountMailData fills the mails about a Studio account's own password
// and address (EXC-988). UserEmail is the recipient; NewEmail is the address an
// account moved to; LinkURL is the confirm, revert or forgot-password link.
type StudioAccountMailData struct {
	UserEmail    string
	NewEmail     string
	LinkURL      string
	ExpiresMin   int
	ExpiresHours int
	ProductName  string
	IPAddress    string
	// SecondStepRemoved says an undo removed a two-step sign-in set up since the change.
	SecondStepRemoved bool
	// OwnershipReturned names the organizations an undo gave back to the account.
	OwnershipReturned []string
	// DatabasesRestoring says databases of those organizations are being brought back from another account's deletion.
	DatabasesRestoring bool
	// OrgName is the organization taken back, in the mail to the account it was taken from.
	OrgName string
	// Revoked counts what else an undo took, one "<count> <kind>" per kind it took any of.
	Revoked []string
	// NotRevoked names the SDK keys an undo could not revoke, empty when there are none.
	NotRevoked string
	// CutOffHours is how far before the request an undo reaches back.
	CutOffHours int
	// Listed counts the access changes an undo listed instead of rolling back, one "<count> <kind>" per kind;
	// ReviewURL is the Studio page that lists them.
	Listed    []string
	ReviewURL string
	// Provider (google or github), LinkedAt and SupportEmail fill the notice that a sign-in was added.
	Provider      string
	LinkedAt      string
	SupportEmail  string
	ProviderLabel string
	// PasswordRemoved says linking also discarded the password of a never-confirmed account.
	PasswordRemoved bool
}

var errStudioAccountMail = errors.New("studio account mail needs plain addresses and an http(s) link")

const studioAccountHTMLOpen = `<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><title>{{.ProductName}} account</title></head>
<body style="font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Helvetica,Arial,sans-serif;color:#111827;">
<div style="max-width:560px;margin:24px auto;padding:0 16px;">
<div style="font-weight:700;font-size:20px;color:#7c3aed;">{{.ProductName}}</div>
`

const studioAccountHTMLClose = `</div></body></html>`

const studioPasswordChangedHTML = studioAccountHTMLOpen + `<p>The password of your {{.ProductName}} account ({{.UserEmail}}) was changed{{if .IPAddress}} from {{.IPAddress}}{{end}}. Every other session was signed out.</p>
<p>If this was not you, reset your password now with "Forgot password" on the sign-in page, and turn on two-step sign-in.</p>
` + studioAccountHTMLClose

const studioPasswordChangedText = `The password of your {{.ProductName}} account ({{.UserEmail}}) was changed{{if .IPAddress}} from {{.IPAddress}}{{end}}. Every other session was signed out.

If this was not you, reset your password now with "Forgot password" on the sign-in page, and turn on two-step sign-in.
`

const studioEmailConfirmHTML = studioAccountHTMLOpen + `<p>Someone asked to move an account on {{.ProductName}} to this address ({{.UserEmail}}).</p>
<p><a href="{{.LinkURL}}">Confirm the new address</a> within {{.ExpiresMin}} minutes. The link works only while you are signed in as the account that asked.</p>
<p style="font-size:12px;word-break:break-all;">{{.LinkURL}}</p>
<p>If you did not ask for this, ignore this message. Do not open the link while signed in to an account of your own.</p>
` + studioAccountHTMLClose

const studioEmailConfirmText = `Someone asked to move an account on {{.ProductName}} to this address ({{.UserEmail}}).

Confirm the new address within {{.ExpiresMin}} minutes. The link works only while you are signed in as the account that asked:
{{.LinkURL}}

If you did not ask for this, ignore this message. Do not open the link while signed in to an account of your own.
`

const studioEmailTakenHTML = studioAccountHTMLOpen + `<p>Someone signed in to an account on {{.ProductName}} asked to move it to {{.UserEmail}}, which already has an account.</p>
<p>Nothing changed. If this was not you, ignore this message.</p>
` + studioAccountHTMLClose

const studioEmailTakenText = `Someone signed in to an account on {{.ProductName}} asked to move it to {{.UserEmail}}, which already has an account.

Nothing changed. If this was not you, ignore this message.
`

const studioEmailChangedHTML = studioAccountHTMLOpen + `<p>The address of your {{.ProductName}} account was changed from {{.UserEmail}} to {{.NewEmail}}. Mail about the account now goes there.</p>
<p>If this was not you, <a href="{{.LinkURL}}">undo the change</a> within {{.ExpiresHours}} hours. Undoing it moves the account back to this address, signs out every session and access key, revokes every SSH key and every key and deploy token the account made, drops invites sent since {{.CutOffHours}} hours before the change was asked for, removes members the account added and any two-step sign-in set up since then, and asks for a new password. Role, policy and service-account changes made since then are listed for you to review, not undone.</p>
<p style="font-size:12px;word-break:break-all;">{{.LinkURL}}</p>
<p>Google or GitHub sign-ins linked through {{.NewEmail}} are removed by the undo; ones linked before the change stay.</p>
` + studioAccountHTMLClose

const studioEmailChangedText = `The address of your {{.ProductName}} account was changed from {{.UserEmail}} to {{.NewEmail}}. Mail about the account now goes there.

If this was not you, undo the change within {{.ExpiresHours}} hours. Undoing it moves the account back to this address, signs out every session and access key, revokes every SSH key and every key and deploy token the account made, drops invites sent since {{.CutOffHours}} hours before the change was asked for, removes members the account added and any two-step sign-in set up since then, and asks for a new password. Role, policy and service-account changes made since then are listed for you to review, not undone:
{{.LinkURL}}

Google or GitHub sign-ins linked through {{.NewEmail}} are removed by the undo; ones linked before the change stay.
`

const studioEmailRevertedHTML = studioAccountHTMLOpen + `<p>Your {{.ProductName}} account is back on {{.UserEmail}}; the change to {{.NewEmail}} was undone. Every session and access key was signed out, every SSH key was revoked, and Google or GitHub sign-ins linked through {{.NewEmail}} were removed.{{if .SecondStepRemoved}} The two-step sign-in set up since the change was removed; turn it on again after you sign in.{{end}}{{if .OwnershipReturned}} You are the owner again of: {{range $i, $item := .OwnershipReturned}}{{if $i}}, {{end}}{{$item}}{{end}}.{{end}}{{if .DatabasesRestoring}} Databases there that another account's deletion had scheduled for deletion are being restored; they stay paused until you resume them.{{end}}{{if .Revoked}} Also revoked: {{range $i, $item := .Revoked}}{{if $i}}, {{end}}{{$item}}{{end}}.{{end}}{{if .NotRevoked}} {{.NotRevoked}}; that is retried until it succeeds, and you can also do it on the project's SDK keys page.{{end}}{{if .Listed}} These access changes were not undone; review them on <a href="{{.ReviewURL}}">{{.ReviewURL}}</a>: {{range $i, $item := .Listed}}{{if $i}}, {{end}}{{$item}}{{end}}.{{end}}</p>
<p>Choose a new password at <a href="{{.LinkURL}}">{{.LinkURL}}</a> before you sign in again.</p>
<p>If a two-step sign-in you do not recognise asks for a code when you sign in, contact support to have it removed.</p>
` + studioAccountHTMLClose

const studioEmailRevertedText = `Your {{.ProductName}} account is back on {{.UserEmail}}; the change to {{.NewEmail}} was undone. Every session and access key was signed out, every SSH key was revoked, and Google or GitHub sign-ins linked through {{.NewEmail}} were removed.{{if .SecondStepRemoved}} The two-step sign-in set up since the change was removed; turn it on again after you sign in.{{end}}{{if .OwnershipReturned}} You are the owner again of: {{range $i, $item := .OwnershipReturned}}{{if $i}}, {{end}}{{$item}}{{end}}.{{end}}{{if .DatabasesRestoring}} Databases there that another account's deletion had scheduled for deletion are being restored; they stay paused until you resume them.{{end}}{{if .Revoked}} Also revoked: {{range $i, $item := .Revoked}}{{if $i}}, {{end}}{{$item}}{{end}}.{{end}}{{if .NotRevoked}} {{.NotRevoked}}; that is retried until it succeeds, and you can also do it on the project's SDK keys page.{{end}}{{if .Listed}} These access changes were not undone; review them on {{.ReviewURL}}: {{range $i, $item := .Listed}}{{if $i}}, {{end}}{{$item}}{{end}}.{{end}}

Choose a new password at {{.LinkURL}} before you sign in again.

If a two-step sign-in you do not recognise asks for a code when you sign in, contact support to have it removed.
`

const studioOwnershipTakenBackHTML = studioAccountHTMLOpen + `<p>Ownership of {{.OrgName}} on {{.ProductName}} went back to its previous owner, who undid a change to their account. You are no longer its accountable owner. This mail went to {{.UserEmail}}.</p>
<p>If this was not expected, contact support.</p>
` + studioAccountHTMLClose

const studioOwnershipTakenBackText = `Ownership of {{.OrgName}} on {{.ProductName}} went back to its previous owner, who undid a change to their account. You are no longer its accountable owner. This mail went to {{.UserEmail}}.

If this was not expected, contact support.
`

const studioSignInLinkedHTML = studioAccountHTMLOpen + `<p>{{.ProviderLabel}} sign-in was added to your {{.ProductName}} account ({{.UserEmail}}) on {{.LinkedAt}}. That {{.ProviderLabel}} account can now sign in to it.</p>
{{if .PasswordRemoved}}<p>Your address had not been confirmed, so the old password was removed and every session was signed out. Use "Forgot password" on the sign-in page to set a new one.</p>
{{end}}<p>If this was not you, secure your email and your {{.ProviderLabel}} account, sign out your other sessions and turn on two-step sign-in, then contact {{if .SupportEmail}}{{.SupportEmail}}{{else}}support{{end}}. Changing your password does not remove this sign-in.</p>
` + studioAccountHTMLClose

const studioSignInLinkedText = `{{.ProviderLabel}} sign-in was added to your {{.ProductName}} account ({{.UserEmail}}) on {{.LinkedAt}}. That {{.ProviderLabel}} account can now sign in to it.
{{if .PasswordRemoved}}
Your address had not been confirmed, so the old password was removed and every session was signed out. Use "Forgot password" on the sign-in page to set a new one.
{{end}}
If this was not you, secure your email and your {{.ProviderLabel}} account, sign out your other sessions and turn on two-step sign-in, then contact {{if .SupportEmail}}{{.SupportEmail}}{{else}}support{{end}}. Changing your password does not remove this sign-in.
`

// prepareStudioAccountMail checks the recipient, the other address when one is
// named, and the link when one is needed, and fills the product name.
func prepareStudioAccountMail(d StudioAccountMailData, needsLink bool) (StudioAccountMailData, error) {
	if !plainAddress(d.UserEmail) || (d.NewEmail != "" && !plainAddress(d.NewEmail)) {
		return d, errStudioAccountMail
	}
	if needsLink && !httpLink(d.LinkURL) {
		return d, errStudioAccountMail
	}
	d.ProductName, d.ExpiresMin = signInDefaults(d.ProductName, d.ExpiresMin)
	return d, nil
}

func httpLink(link string) bool {
	parsed, err := url.Parse(link)
	return err == nil && (parsed.Scheme == "https" || parsed.Scheme == "http") && parsed.Host != ""
}

// buildStudioAccountMail renders one of the mails; subject gets the product name.
func buildStudioAccountMail(d StudioAccountMailData, needsLink bool, html, text string, subject func(product string) string, template string) (Message, error) {
	d, err := prepareStudioAccountMail(d, needsLink)
	if err != nil {
		return Message{}, err
	}
	return renderSignIn(html, text, subject(d.ProductName), template, d.ProductName, d)
}

func accountSubject(prefix string) func(string) string {
	return func(product string) string { return prefix + product + accountSuffix }
}

// BuildStudioPasswordChangedEmail tells the account its password was changed.
func BuildStudioPasswordChangedEmail(d StudioAccountMailData) (Message, error) {
	subject := func(product string) string { return "Your " + product + " password was changed" }
	return buildStudioAccountMail(d, false, studioPasswordChangedHTML, studioPasswordChangedText, subject, "studio_password_changed")
}

// BuildStudioEmailChangeConfirmEmail mails the new address the link that confirms it.
func BuildStudioEmailChangeConfirmEmail(d StudioAccountMailData) (Message, error) {
	return buildStudioAccountMail(d, true, studioEmailConfirmHTML, studioEmailConfirmText, accountSubject("Confirm the new address of your "), "studio_email_change_confirm")
}

// BuildStudioEmailTakenEmail tells an address that already has an account that a move to it was asked for.
func BuildStudioEmailTakenEmail(d StudioAccountMailData) (Message, error) {
	return buildStudioAccountMail(d, false, studioEmailTakenHTML, studioEmailTakenText, func(product string) string {
		return "Someone tried to move an account on " + product + " to this address"
	}, "studio_email_change_taken")
}

// BuildStudioEmailChangedEmail tells the old address the account moved, with the link that undoes it.
func BuildStudioEmailChangedEmail(d StudioAccountMailData) (Message, error) {
	if d.NewEmail == "" {
		return Message{}, errStudioAccountMail
	}
	return buildStudioAccountMail(d, true, studioEmailChangedHTML, studioEmailChangedText, func(product string) string { return "The address of your " + product + " account was changed" }, "studio_email_changed")
}

// BuildStudioEmailRevertedEmail tells the restored address the change was undone and a new password is needed.
func BuildStudioEmailRevertedEmail(d StudioAccountMailData) (Message, error) {
	names := make([]string, len(d.OwnershipReturned))
	for i, name := range d.OwnershipReturned {
		names[i] = mailOrgName(name)
	}
	d.OwnershipReturned = names
	return buildStudioAccountMail(d, true, studioEmailRevertedHTML, studioEmailRevertedText, accountSubject("A change of address was undone on your "), "studio_email_reverted")
}

// mailOrgName is an organization's name in a security mail: cut down as a project's name is, so a name
// someone chose carries no markup and no link.
func mailOrgName(name string) string {
	if plain := PlainProjectName(name); plain != "" {
		return plain
	}
	return "an organization"
}

// BuildStudioOwnershipTakenBackEmail tells the account an undo took an organization back from.
func BuildStudioOwnershipTakenBackEmail(d StudioAccountMailData) (Message, error) {
	d.OrgName = mailOrgName(d.OrgName)
	subject := func(product string) string {
		return "Ownership of " + d.OrgName + " on " + product + " went back to its previous owner"
	}
	return buildStudioAccountMail(d, false, studioOwnershipTakenBackHTML, studioOwnershipTakenBackText, subject, "studio_ownership_taken_back")
}

// BuildStudioSignInLinkedEmail tells an existing account that Google or GitHub can now sign in to it.
func BuildStudioSignInLinkedEmail(d StudioAccountMailData) (Message, error) {
	label, ok := methodLabel(d.Provider, "")
	if !ok || d.Provider == "email" {
		return Message{}, errAccountMethod
	}
	d.ProviderLabel = label
	subject := func(product string) string { return label + " sign-in was added to your " + product + " account" }
	return buildStudioAccountMail(d, false, studioSignInLinkedHTML, studioSignInLinkedText, subject, "studio_sign_in_linked")
}
