// Package features decides whether a feature that ships dark is on (EXC-554).
// Feature code asks Flags with the request's context and never reads the
// environment, so per-org overrides or a flag service can replace Static
// later without touching it.
package features

import (
	"context"
	"net/http"
)

type Feature string

const (
	// SuspensionEmails mails the account holder when an admin suspends the
	// account: the rule, what was stopped and how to appeal (EXC-841). Off, a
	// suspension is silent as before.
	SuspensionEmails Feature = "suspensionemails"
	// LimitedTrial makes a new account limited until it is verified through its
	// GitHub account: the trust state, the resolver that answers it, and later
	// the verify flow and its limits (EXC-899). Off: every account behaves as full.
	LimitedTrial Feature = "limitedtrial"
	// Credits is the credit ledger: the sign-up credit, admin grants, the
	// balance in Studio and the statement (EXC-866). Off: no route, no
	// sweeper, no grant, and Studio shows today's Usage page.
	Credits Feature = "credits"
	// PlanBudget is the CPU/RAM/disk budget of a plan: every step that grows an
	// org's services is admitted against it under the org lock, and refused with
	// a 409 naming what is left (EXC-901). Off: no budget is read or enforced.
	PlanBudget Feature = "planbudget"
	// CreditBurn is usage metering: every five minutes what an org reserves is
	// sampled, and every settled hour is drawn from its credit (EXC-866). Needs
	// Credits and PlanBudget, and refuses to start without them. Off: nothing is
	// sampled or billed, and a credit lot expires by the clock.
	CreditBurn Feature = "creditburn"
	// FreeLimits holds apps to their plan's limits: an outbound bandwidth cap and
	// an optional ban on WebSocket upgrades at the public route (EXC-899). Free
	// is capped whether or not the owner is verified. Off: no app is limited.
	FreeLimits Feature = "freelimits"
	// SSHBastion is free outside database access through our own SSH server,
	// forwarding only, reached with keys users register in Studio (EXC-966).
	// Kubernetes only: v1 ships no bastion on a single host. Off: no route is
	// mounted and nothing listens.
	SSHBastion Feature = "sshbastion"
	// StudioV2 is the cloud-console layout of Studio: new top bar, navigation
	// and shared tables. Frontend only; the server just reports it (EXC-762).
	StudioV2 Feature = "studio_v2"
)

// All is every declared feature; Studio is told the state of each.
func All() []Feature {
	return []Feature{SuspensionEmails, LimitedTrial, Credits, PlanBudget, CreditBurn, FreeLimits, SSHBastion, StudioV2}
}

// Retired are the names of flags that were removed once their feature was on
// everywhere (EXC-902). They are no longer features: nothing reads or sets
// them, but a client that reads the reported state of one still finds it, true.
var Retired = []string{
	"mcp", "pipeline", "appstorage", "mysql", "appruntimelogin", "freewalupload", "functionhtmlguard",
	"hostlogs", "mcpconfirm", "onetimecredentials", "proxyblock", "signupguard", "walarchivealert",
	"advisors", "slowqueries", "logretention", "logdrains", "metricsendpoint", "requestmetrics", "hostmetrics",
	"templatecatalog", "maintenanceupdates", "crashloopguard", "iam", "iamenforce",
	"mysqlpitr", "backfill", "authoauth", "authotp", "authuser", "authguest", "authmfa", "sitesserver", "authhooks", "dballowlist", "dbreadaddress", "dbreadrole", "dbha", "dbcopy", "majorupgrade", "logdeletion", "s3", "sitepreviews", "apppreviews", "functioninvoke", "appimagepin", "selfheal", "netmeter", "behaviourreview", "adminanalytics", "appdiskrwop", "appdiskpreparedswitch", "accesskeys", "projectstoreshadow", "attackview", "readreplicas", "multidatabase", "failedretry", "projectcontainers", "documentdbrealtime", "tunneltemplate", "documentdbengine", "app_blue_green", "app_surge_billing", "app_canary", "queryactivity", "accountdelete", "heldbackupwriter",
}

type Flags interface {
	Enabled(ctx context.Context, feature Feature) bool
}

// Static is decided once at startup, the same for every caller.
type Static struct {
	on map[Feature]bool
}

// NewStatic switches on the named features; an undeclared name stays off.
func NewStatic(on ...Feature) Static {
	declared := map[Feature]bool{}
	for _, feature := range All() {
		declared[feature] = true
	}
	enabled := map[Feature]bool{}
	for _, feature := range on {
		if declared[feature] {
			enabled[feature] = true
		}
	}
	return Static{on: enabled}
}

func (s Static) Enabled(_ context.Context, feature Feature) bool {
	return s.on[feature]
}

// Enabled treats missing flags as everything off.
func Enabled(ctx context.Context, flags Flags, feature Feature) bool {
	return flags != nil && flags.Enabled(ctx, feature)
}

// Snapshot is the state of every declared feature, keyed by name, and every
// retired name as on.
func Snapshot(ctx context.Context, flags Flags) map[string]bool {
	out := make(map[string]bool, len(All())+len(Retired))
	for _, name := range Retired {
		out[name] = true
	}
	for _, feature := range All() {
		out[string(feature)] = Enabled(ctx, flags, feature)
	}
	return out
}

// Require answers a route of a feature that is off exactly as an unmounted route.
func Require(flags Flags, feature Feature) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !Enabled(r.Context(), flags, feature) {
				http.NotFound(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
