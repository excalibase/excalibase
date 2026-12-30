package routepolicy

import "testing"

// ownerlessSessionRoutes are the only routes any signed-in caller may reach
// with no tenant resource to bind to and no platform permission to hold. Each
// one answers only about the caller themself or about public catalogue data.
//
// Adding a route here is a decision: /api/capacity once sat in this shape
// (Owner: OwnerNone, nothing else) and handed every customer the cluster's CPU,
// memory and per-tier project counts (EXC-761). A route that discloses
// platform data takes a Permission instead.
var ownerlessSessionRoutes = map[string]string{
	"POST /api/email/verify/send":            "mails the caller's own verification flow",
	"POST /api/credits/terms":                "the caller accepts the credit terms for themself",
	"GET /api/notices/active":                "the open Studio notice, text and level only, for every signed-in user (EXC-950)",
	"GET /api/tiers/":                        "tier specs for the provision page",
	"GET /api/postgres/catalog":              "supported PostgreSQL majors",
	"GET /api/mysql/catalog":                 "supported MySQL versions",
	"GET /api/alerts/":                       "the handler scopes the list to the caller's projects",
	"GET /api/alerts/history":                "the handler scopes the list to the caller's projects",
	"GET /api/auth/me":                       "the caller's own identity",
	"POST /api/help/ask":                     "a question answered from the published docs; nothing of any account is read, and each user has a daily limit (EXC-1190)",
	"GET /api/auth/mfa/":                     "whether the caller's own account has two-step sign-in on",
	"POST /api/auth/mfa/enroll":              "the caller sets up two-step sign-in for themself",
	"POST /api/auth/mfa/enroll/confirm":      "the caller confirms their own set-up with a code",
	"POST /api/auth/mfa/disable":             "the caller turns off their own two-step sign-in with a code",
	"GET /api/auth/ssh-keys/":                "lists the caller's own SSH keys; the store scopes it to the caller (EXC-966)",
	"POST /api/auth/ssh-keys/challenge":      "issues a challenge bound to the caller's own account (EXC-966)",
	"POST /api/auth/ssh-keys/":               "adds a key to the caller's own account after a fresh password check (EXC-966)",
	"POST /api/auth/ssh-keys/confirm":        "activates a pending key of the caller's own account; the token is scoped to the caller in the statement (EXC-966)",
	"DELETE /api/auth/ssh-keys/{keyId}":      "revokes the caller's own key; the statement is scoped to the caller (EXC-966)",
	"GET /api/orgs/":                         "the caller's own orgs",
	"GET /api/projects":                      "lists only the containers of the caller's own orgs",
	"POST /api/projects":                     "the handler needs the create-project right in the named org and a free slot",
	"POST /api/orgs/":                        "the creator becomes the owner",
	"POST /api/orgs/invites/accept":          "the invite token is the credential",
	"GET /api/provision/":                    "the handler scopes the list to the caller's orgs",
	"POST /api/provision/":                   "the handler checks the caller's org",
	"POST /api/provision/estimate":           "a price calculation over the request's own numbers",
	"POST /internal/s3gateway/authorize":     "refused to anyone but the S3 gateway's token (s3gateway:serve) by RequireCapability",
	"POST /internal/s3gateway/buckets":       "refused to anyone but the S3 gateway's token (s3gateway:serve) by RequireCapability",
	"POST /internal/s3gateway/bucket":        "refused to anyone but the S3 gateway's token (s3gateway:serve) by RequireCapability",
	"POST /internal/s3gateway/objects":       "refused to anyone but the S3 gateway's token (s3gateway:serve) by RequireCapability",
	"POST /internal/s3gateway/object":        "refused to anyone but the S3 gateway's token (s3gateway:serve) by RequireCapability",
	"POST /internal/s3gateway/put":           "refused to anyone but the S3 gateway's token (s3gateway:serve) by RequireCapability",
	"POST /internal/s3gateway/putdone":       "refused to anyone but the S3 gateway's token (s3gateway:serve) by RequireCapability",
	"POST /internal/s3gateway/delete":        "refused to anyone but the S3 gateway's token (s3gateway:serve) by RequireCapability",
	"POST /internal/s3gateway/deletemany":    "refused to anyone but the S3 gateway's token (s3gateway:serve) by RequireCapability",
	"POST /internal/s3gateway/mpcreate":      "refused to anyone but the S3 gateway's token (s3gateway:serve) by RequireCapability",
	"POST /internal/s3gateway/mppart":        "refused to anyone but the S3 gateway's token (s3gateway:serve) by RequireCapability",
	"POST /internal/s3gateway/mpcomplete":    "refused to anyone but the S3 gateway's token (s3gateway:serve) by RequireCapability",
	"POST /internal/s3gateway/mpabort":       "refused to anyone but the S3 gateway's token (s3gateway:serve) by RequireCapability",
	"POST /internal/s3gateway/mpparts":       "refused to anyone but the S3 gateway's token (s3gateway:serve) by RequireCapability",
	"POST /api/ended-sessions":               "refused to anyone but the auth service's token (sessions:end) by RequireCapability",
	"GET /api/revoked-api-keys":              "refused to anyone but the engine's token (projects:info:read) by RequireCapability",
	"POST /internal/email/send":              "refused to anyone but the auth service's token in the handler",
	"POST /internal/ssh/authorize":           "refused to anyone but the SSH bastion's token (sshbastion:authorize) by RequireCapability",
	"POST /internal/ssh/recheck":             "refused to anyone but the SSH bastion's token (sshbastion:recheck) by RequireCapability",
	"GET /internal/ssh/events":               "refused to anyone but the SSH bastion's token (sshbastion:recheck) by RequireCapability",
	"POST /internal/ssh/report":              "refused to anyone but the SSH bastion's token (sshbastion:report) by RequireCapability",
	"GET /api/auth/account/deletion-preview": "previews the caller's own deletion; the store scopes it to the caller (EXC-989)",
	"POST /api/auth/account/delete":          "deletes the caller's own account after a fresh password and second step (EXC-989)",
	"POST /api/auth/account/delete/confirm":  "the caller confirms their own deletion with the token mailed to them (EXC-989)",
	"POST /api/auth/password":                "the caller changes their own password after proving it again (EXC-988)",
	"GET /api/auth/email-change":             "the caller's own open change of address (EXC-988)",
	"POST /api/auth/email-change":            "the caller asks to move their own account after proving the password again (EXC-988)",
	"DELETE /api/auth/email-change":          "drops the caller's own open change (EXC-988)",
	"POST /api/auth/email-change/confirm":    "confirms the caller's own change; the store binds the token to the caller (EXC-988)",
	"GET /api/auth/email-change/undone":      "the access changes the caller's own last undo listed (EXC-988)",
	"POST /api/auth/mfa/recovery-codes":      "the caller replaces their own recovery codes with the password and an app code (EXC-990)",
	"GET /api/auth/sessions/":                "lists the caller's own browser sessions; the store scopes it to the caller (EXC-990)",
	"DELETE /api/auth/sessions/{sessionId}":  "ends one of the caller's own sessions; the statement is scoped to the caller (EXC-990)",
	"POST /api/auth/sessions/revoke-others":  "ends the caller's own other sessions; the statement is scoped to the caller (EXC-990)",
	"GET /api/trust/":                        "the caller's own trust state (EXC-899)",
	"POST /api/trust/github/start":           "starts the caller's own GitHub verification (EXC-899)",
	"GET /internal/ssh/keys":                 "refused to anyone but the SSH bastion's token (sshbastion:keys:read) by RequireCapability",
	"GET /internal/ssh/denylist":             "refused to anyone but the SSH bastion's token (sshbastion:denylist:read) by RequireCapability",

	"GET /api/admin/triage/queue":                "refused to anyone but the triage agent's token (triage:read) by RequireCapability",
	"GET /api/admin/triage/reviews/{id}/context": "refused to anyone but the triage agent's token (triage:read) by RequireCapability",
	"POST /api/admin/triage/reviews/{id}/report": "refused to anyone but the triage agent's token (triage:write) by RequireCapability",
	"POST /api/admin/triage/runs":                "refused to anyone but the triage agent's token (triage:write) by RequireCapability",
}

func TestOwnerlessSessionRoutesAreAnExplicitList(t *testing.T) {
	seen := map[string]bool{}
	for _, row := range Table() {
		if row.Auth != AuthSession || row.Owner != OwnerNone || row.Permission != "" {
			continue
		}
		for _, method := range row.expandMethods() {
			key := method + " " + row.Pattern
			seen[key] = true
			if _, ok := ownerlessSessionRoutes[key]; !ok {
				t.Errorf("%s names no owner and needs no permission, so any signed-in user may call it: "+
					"give it a Permission or an Owner, or add it to ownerlessSessionRoutes with the reason", key)
			}
		}
	}
	for key := range ownerlessSessionRoutes {
		if !seen[key] {
			t.Errorf("ownerlessSessionRoutes lists %s, which is not an ownerless session route any more", key)
		}
	}
}
