package email

import (
	"errors"
	"strconv"
	"time"
)

// SSHKeyNoticeData populates the mail an account gets when one of its SSH
// bastion keys is added or revoked (EXC-966). Only public data goes in it.
type SSHKeyNoticeData struct {
	UserEmail   string
	KeyName     string
	Fingerprint string
	Algorithm   string
	// Added is true for a new key, false for a revoked one.
	Added       bool
	ExpiresAt   *time.Time
	ProductName string
	KeysURL     string
	// ConfirmURL and ExpiresMin are for the confirmation link; DaysLeft for the expiry reminder.
	ConfirmURL string
	ExpiresMin int
	DaysLeft   int
	// Filled by the builder.
	QuotedName string
	Expires    string
}

// accountSuffix ends a subject line that names the product.
const accountSuffix = " account"

var errSSHKeyNotice = errors.New("ssh key notice needs a plain address and a fingerprint")

const sshKeyNoticeHTML = `<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><title>{{.ProductName}} SSH keys</title></head>
<body style="font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Helvetica,Arial,sans-serif;color:#111827;">
<div style="max-width:560px;margin:24px auto;padding:0 16px;">
<div style="font-weight:700;font-size:20px;color:#7c3aed;">{{.ProductName}}</div>
<p>{{if .Added}}An SSH key was added to{{else}}An SSH key was revoked on{{end}} your {{.ProductName}} account ({{.UserEmail}}).</p>
<p>Name: {{.QuotedName}}<br>
Type: {{.Algorithm}}<br>
Fingerprint: <code>{{.Fingerprint}}</code>{{if .Added}}<br>
Expires: {{.Expires}}{{end}}</p>
{{if .Added}}<p>This key can now open SSH tunnels to the databases you can reach. If you did not add it, revoke it{{if .KeysURL}} at <a href="{{.KeysURL}}">{{.KeysURL}}</a>{{end}} and change your password.</p>
{{else}}<p>This key can no longer open SSH tunnels. If you did not revoke it, check your keys{{if .KeysURL}} at <a href="{{.KeysURL}}">{{.KeysURL}}</a>{{end}} and change your password.</p>
{{end}}</div></body></html>`

const sshKeyNoticeText = `{{if .Added}}An SSH key was added to{{else}}An SSH key was revoked on{{end}} your {{.ProductName}} account ({{.UserEmail}}).

Name: {{.QuotedName}}
Type: {{.Algorithm}}
Fingerprint: {{.Fingerprint}}{{if .Added}}
Expires: {{.Expires}}{{end}}

{{if .Added}}This key can now open SSH tunnels to the databases you can reach. If you did not add it, revoke it{{if .KeysURL}} at {{.KeysURL}}{{end}} and change your password.
{{else}}This key can no longer open SSH tunnels. If you did not revoke it, check your keys{{if .KeysURL}} at {{.KeysURL}}{{end}} and change your password.
{{end}}`

const sshKeyHTMLOpen = `<!DOCTYPE html>
<html lang="en"><head><meta charset="utf-8"><title>{{.ProductName}} SSH keys</title></head>
<body style="font-family:-apple-system,BlinkMacSystemFont,'Segoe UI',Helvetica,Arial,sans-serif;color:#111827;">
<div style="max-width:560px;margin:24px auto;padding:0 16px;">
<div style="font-weight:700;font-size:20px;color:#7c3aed;">{{.ProductName}}</div>
`

const sshKeyHTMLDetails = `<p>Name: {{.QuotedName}}<br>
Type: {{.Algorithm}}<br>
Fingerprint: <code>{{.Fingerprint}}</code><br>
Expires: {{.Expires}}</p>
`

const sshKeyTextDetails = `Name: {{.QuotedName}}
Type: {{.Algorithm}}
Fingerprint: {{.Fingerprint}}
Expires: {{.Expires}}
`

const sshKeyConfirmHTML = sshKeyHTMLOpen + `<p>Someone signed in to your {{.ProductName}} account ({{.UserEmail}}) asked to add this SSH key:</p>
` + sshKeyHTMLDetails + `<p><a href="{{.ConfirmURL}}">Confirm this key</a> within {{.ExpiresMin}} minutes, in the browser where you are signed in. Until then the key does nothing.</p>
<p style="font-size:12px;word-break:break-all;">{{.ConfirmURL}}</p>
<p>If you did not ask for this, do not use the link, and check who can sign in to your account.</p>
</div></body></html>`

const sshKeyConfirmText = `Someone signed in to your {{.ProductName}} account ({{.UserEmail}}) asked to add this SSH key:

` + sshKeyTextDetails + `
Confirm it within {{.ExpiresMin}} minutes, in the browser where you are signed in. Until then the key does nothing:
{{.ConfirmURL}}

If you did not ask for this, do not use the link, and check who can sign in to your account.
`

const sshKeyExpiryHTML = sshKeyHTMLOpen + `<p>An SSH key on your {{.ProductName}} account ({{.UserEmail}}) expires in {{.DaysLeft}} days.</p>
` + sshKeyHTMLDetails + `<p>After that it can no longer open SSH tunnels, and anything that connects with it stops working. Add a new key before then{{if .KeysURL}} at <a href="{{.KeysURL}}">{{.KeysURL}}</a>{{end}}.</p>
</div></body></html>`

const sshKeyExpiryText = `An SSH key on your {{.ProductName}} account ({{.UserEmail}}) expires in {{.DaysLeft}} days.

` + sshKeyTextDetails + `
After that it can no longer open SSH tunnels, and anything that connects with it stops working. Add a new key before then{{if .KeysURL}} at {{.KeysURL}}{{end}}.
`

var (
	errSSHKeyConfirmLink = errors.New("ssh key confirmation needs an http(s) link")
	errSSHKeyExpiry      = errors.New("ssh key expiry reminder needs an expiry and the days left")
)

// prepareSSHKeyMail checks the address and fingerprint and fills the shared
// fields. The key name is the user's own text, so it is quoted onto one line.
func prepareSSHKeyMail(d SSHKeyNoticeData) (SSHKeyNoticeData, error) {
	if d.Fingerprint == "" || !plainAddress(d.UserEmail) {
		return d, errSSHKeyNotice
	}
	d.ProductName, _ = signInDefaults(d.ProductName, 0)
	d.QuotedName = strconv.Quote(d.KeyName)
	d.Expires = "it does not expire"
	if d.ExpiresAt != nil {
		d.Expires = d.ExpiresAt.UTC().Format("2 January 2006")
	}
	return d, nil
}

// BuildSSHKeyNoticeEmail renders the notice. To is left for the caller.
func BuildSSHKeyNoticeEmail(d SSHKeyNoticeData) (Message, error) {
	d, err := prepareSSHKeyMail(d)
	if err != nil {
		return Message{}, err
	}
	subject, template := "An SSH key was revoked on your "+d.ProductName+accountSuffix, "ssh_key_revoked"
	if d.Added {
		subject, template = "An SSH key was added to your "+d.ProductName+accountSuffix, "ssh_key_added"
	}
	return renderSignIn(sshKeyNoticeHTML, sshKeyNoticeText, subject, template, d.ProductName, d)
}

// BuildSSHKeyConfirmEmail renders the link that activates a key an account
// with no password has proved it holds.
func BuildSSHKeyConfirmEmail(d SSHKeyNoticeData) (Message, error) {
	d, err := prepareSSHKeyMail(d)
	if err != nil {
		return Message{}, err
	}
	if siteHost(d.ConfirmURL) == "" || d.ExpiresMin <= 0 {
		return Message{}, errSSHKeyConfirmLink
	}
	return renderSignIn(sshKeyConfirmHTML, sshKeyConfirmText, "Confirm the SSH key for your "+d.ProductName+accountSuffix, "ssh_key_confirm", d.ProductName, d)
}

// BuildSSHKeyExpiryEmail renders the reminder sent before a key expires.
func BuildSSHKeyExpiryEmail(d SSHKeyNoticeData) (Message, error) {
	d, err := prepareSSHKeyMail(d)
	if err != nil {
		return Message{}, err
	}
	if d.ExpiresAt == nil || d.DaysLeft <= 0 {
		return Message{}, errSSHKeyExpiry
	}
	subject := "An SSH key on your " + d.ProductName + " account expires in " + strconv.Itoa(d.DaysLeft) + " days"
	return renderSignIn(sshKeyExpiryHTML, sshKeyExpiryText, subject, "ssh_key_expiring", d.ProductName, d)
}
