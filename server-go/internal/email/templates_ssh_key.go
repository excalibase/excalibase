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
	// Filled by the builder.
	QuotedName string
	Expires    string
}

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

// BuildSSHKeyNoticeEmail renders the notice. To is left for the caller. The
// key name is the user's own text, so it is quoted onto one line.
func BuildSSHKeyNoticeEmail(d SSHKeyNoticeData) (Message, error) {
	if d.Fingerprint == "" || !plainAddress(d.UserEmail) {
		return Message{}, errSSHKeyNotice
	}
	d.ProductName, _ = signInDefaults(d.ProductName, 0)
	d.QuotedName = strconv.Quote(d.KeyName)
	d.Expires = "it does not expire"
	if d.ExpiresAt != nil {
		d.Expires = d.ExpiresAt.UTC().Format("2 January 2006")
	}
	subject, template := "An SSH key was revoked on your "+d.ProductName+" account", "ssh_key_revoked"
	if d.Added {
		subject, template = "An SSH key was added to your "+d.ProductName+" account", "ssh_key_added"
	}
	return renderSignIn(sshKeyNoticeHTML, sshKeyNoticeText, subject, template, d.ProductName, d)
}
