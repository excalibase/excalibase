package service

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// What a customer reads about a custom domain is one of the platform's own sentences (EXC-1070): a
// network or certificate error names the platform's own addresses and objects.

const internalDetail = "10.9.8.7"

func wantCustomerReason(t *testing.T, got, want string) {
	t.Helper()
	if !strings.Contains(got, want) {
		t.Errorf("reason = %q, want it to say %q", got, want)
	}
	for _, internal := range []string{internalDetail, "read udp", "dial tcp", "lookup ", "order resource"} {
		if strings.Contains(got, internal) {
			t.Errorf("reason = %q shows %q", got, internal)
		}
	}
}

func TestSweep_AFailedCNAMELookupShowsNoNetworkError(t *testing.T) {
	f := newDomainFixture(t)
	d := verified(t, f, stuckHost)
	f.dns.err = errors.New("read answer: read udp " + internalDetail + ":4000->" + internalDetail + ":53: i/o timeout")
	f.now = f.now.Add(apphost.DomainRecheckInterval + time.Hour)
	f.svc.Sweep(context.Background())
	wantCustomerReason(t, f.store.status(d.ID).FailureReason, "the CNAME of "+stuckHost+" could not be looked up")
}

// Messages as the certificate authority and cert-manager write them. The types are RFC 8555 section 6.7;
// the rate limit sentences are those of Let's Encrypt's server (boulder, ratelimits/limiter.go); the
// wrappers are cert-manager's (challenge and order status.reason, the request's failed condition).
const (
	acmeChallenge = "Error accepting authorization: acme: authorization error for shop.example.com: "
	acmeOrder     = "Failed to create Order: 429 urn:ietf:params:acme:error:rateLimited: "
	acmeType      = "urn:ietf:params:acme:error:"
)

var causeCases = []struct{ name, raw, want string }{
	{"no dns", acmeChallenge + "400 " + acmeType + "dns: DNS problem: NXDOMAIN looking up A for shop.example.com - check that a DNS record exists for this domain", "found no DNS record"},
	{"no address", acmeChallenge + "400 " + acmeType + "dns: DNS problem: no valid IP addresses found for shop.example.com", "found no DNS record"},
	{"dns timeout", acmeChallenge + "400 " + acmeType + "dns: DNS problem: query timed out looking up A for shop.example.com", "name servers"},
	{"dnssec", acmeChallenge + "400 " + acmeType + "dns: DNS problem: looking up A for shop.example.com: DNSSEC: Bogus", "name servers"},
	{"quota", `Failed to wait for order resource: secrets "x" is forbidden: exceeded quota: tenant`, apphost.OurFaultReason},
	{"webhook", `Internal error occurred: failed calling webhook "webhook.cert-manager.io": no endpoints available`, apphost.OurFaultReason},
	{"bare timeout", `Post "https://acme.example/acme/new-order": net/http: TLS handshake timeout`, apphost.OurFaultReason},
	{"name servers", acmeChallenge + "400 " + acmeType + "dns: DNS problem: SERVFAIL looking up CAA for shop.example.com - the domain's nameservers may be malfunctioning", "name servers"},
	{"caa", acmeChallenge + "403 " + acmeType + "caa: CAA record for shop.example.com prevents issuance", "CAA record"},
	{"port 80", acmeChallenge + "400 " + acmeType + "connection: " + internalDetail + ": Fetching http://shop.example.com/.well-known/acme-challenge/t: Timeout during connect (likely firewall problem)", "port 80"},
	{"redirects", acmeChallenge + "400 " + acmeType + "connection: " + internalDetail + ": Fetching http://shop.example.com/x: Too many redirects", "redirects too many times"},
	{"wrong answer", acmeChallenge + "403 " + acmeType + "unauthorized: " + internalDetail + ": Invalid response from http://shop.example.com/.well-known/acme-challenge/t: 404", "something else answers"},
	{"tls", acmeChallenge + "400 " + acmeType + "tls: " + internalDetail + ": Fetching https://shop.example.com/x: remote error: tls: internal error", "HTTPS"},
	{"rejected", "Failed to create Order: 400 " + acmeType + "rejectedIdentifier: Cannot issue for \"shop.example.com\": The ACME server refuses to issue a certificate for this domain name, because it is forbidden by policy", "will not issue"},
	{"failed attempts", acmeOrder + `too many failed authorizations (5) for "shop.example.com" in the last 1h0m0s, retry after 2026-12-24 10:00:00 UTC`, "failed attempts for this domain; check its DNS record and wait (possible again after 2026-12-24 10:00:00 UTC)"},
	{"weekly certificates", acmeOrder + `too many certificates (50) already issued for "example.com" in the last 168h0m0s, retry after 2026-12-30 08:30:00 UTC`, "up to a week (possible again after 2026-12-30 08:30:00 UTC)"},
	{"same names", acmeOrder + "too many certificates (5) already issued for this exact set of identifiers in the last 168h0m0s", "up to a week"},
	{"our account's limit", acmeOrder + "too many new orders (300) from this account in the last 3h0m0s, retry after 2026-12-24 10:00:00 UTC", apphost.OurFaultReason},
	{"authority error", "Failed to create Order: 500 " + acmeType + "serverInternal: Error creating new order", apphost.OurFaultReason},
	{"our account", "Failed to create Order: 403 " + acmeType + "unauthorized: Account is not valid, has status \"deactivated\"", apphost.OurFaultReason},
	{"our deadline", "unexpected non-ACME API error: context deadline exceeded", apphost.OurFaultReason},
	{"authority unreachable", `Failed to create Order: Post "https://acme.example/acme/new-order": dial tcp ` + internalDetail + `:443: i/o timeout`, apphost.OurFaultReason},
	{"not routed", "shop.example.com is not routed yet", apphost.OurFaultReason},
	{"edge down", "the edge serves no valid certificate for x yet: dial tcp " + internalDetail + ":443: connect: connection refused", apphost.OurFaultReason},
	{"cut off", `The certificate request has failed to complete and will be retried: Failed to wait for order resource "app-x-1" to become ready: order is in "invalid" state: `, "if they are right, " + apphost.OurFaultReason},
}

func TestSweep_ACertificateFailureShowsOurSentence(t *testing.T) {
	for _, cause := range causeCases {
		for _, state := range []k8s.CertificateState{{AcmeError: cause.raw}, {Failure: cause.raw}} {
			t.Run(cause.name, func(t *testing.T) {
				f := newDomainFixture(t)
				d := verified(t, f, stuckHost)
				f.kube.DomainCerts[stuckHost] = state
				f.svc.Sweep(context.Background())
				got := f.store.status(d.ID)
				if got.Status != apphost.DomainIssueFailed {
					t.Fatalf("status = %q", got.Status)
				}
				wantCustomerReason(t, got.FailureReason, cause.want)
				// What was stored is one of ours, so reading it keeps it.
				listed, err := f.svc.List(context.Background(), f.app.ProjectID, f.app.ID)
				if err != nil || len(listed) != 1 || listed[0].FailureReason != got.FailureReason {
					t.Fatalf("read back %v %+v, want %q", err, listed, got.FailureReason)
				}
			})
		}
	}
}

// A name the authority refuses never works, so nothing says it will be tried again, also while the next
// attempt is running.
func TestSweep_ARejectedNameIsNotPromisedAnotherTry(t *testing.T) {
	f := newDomainFixture(t)
	d := verified(t, f, stuckHost)
	f.kube.DomainCerts[stuckHost] = k8s.CertificateState{AcmeError: acmeType + "rejectedIdentifier: Cannot issue"}
	f.svc.Sweep(context.Background())
	f.kube.DomainCerts[stuckHost] = k8s.CertificateState{Since: f.now.Add(-2 * time.Hour)}
	f.svc.Sweep(context.Background())
	got := f.store.status(d.ID).FailureReason
	if got != certificateRejected || strings.Contains(got, "again") {
		t.Fatalf("reason = %q", got)
	}
}

// The app's own hostname is on the platform's domain: there is nothing for the customer to fix there.
func TestHostCertificate_AFailureIsOursToFix(t *testing.T) {
	states := []k8s.CertificateState{{Since: time.Date(2026, 9, 27, 8, 0, 0, 0, time.UTC)}}
	for _, cause := range causeCases {
		states = append(states, k8s.CertificateState{Failure: cause.raw})
	}
	for _, state := range states {
		f := newDomainFixture(t)
		f.kube.HostCerts = map[string]k8s.CertificateState{testDeployNamespace + "/" + f.app.Name: state}
		view, err := f.svc.HostCertificate(context.Background(), f.app.ProjectID, f.app.ID)
		if err != nil {
			t.Fatal(err)
		}
		wantCustomerReason(t, view.FailureReason, apphost.OurFaultReason)
		if strings.Contains(view.FailureReason, "DNS") {
			t.Errorf("our own hostname asks for a DNS fix: %q", view.FailureReason)
		}
	}
}

// The raw text is logged once for each change of it, not on every poll, and escaped.
func TestSweep_LogsTheRawCauseOncePerChange(t *testing.T) {
	var logged bytes.Buffer
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	f := newDomainFixture(t)
	verified(t, f, stuckHost)
	for _, raw := range []string{"first\nforged line", "first\nforged line", "second"} {
		f.kube.DomainCerts[stuckHost] = k8s.CertificateState{Failure: raw}
		f.svc.Sweep(context.Background())
	}
	if got := logged.String(); strings.Count(got, "forged line") != 1 || !strings.Contains(got, `first\nforged line`) || !strings.Contains(got, "second") {
		t.Fatalf("log = %s", got)
	}
}

// At the last failure the route is taken away, so the text does not say we go on trying.
func TestSweep_ADetachedDomainSaysToVerifyAgain(t *testing.T) {
	f := newDomainFixture(t)
	d := verified(t, f, stuckHost)
	f.dns.err = errors.New("resolver down")
	for range apphost.DomainDetachAfter {
		f.now = f.now.Add(apphost.DomainRecheckInterval + time.Hour)
		f.svc.Sweep(context.Background())
	}
	got := f.store.status(d.ID)
	if got.Status != apphost.DomainDetached || !strings.Contains(got.FailureReason, "verify it again") || strings.Contains(got.FailureReason, "try again") {
		t.Fatalf("status = %+v", got)
	}
	if err := f.store.SetStatus(d.ID, apphost.DomainDetached, "old text "+internalDetail, 7, f.now); err != nil {
		t.Fatal(err)
	}
	listed, err := f.svc.List(context.Background(), f.app.ProjectID, f.app.ID)
	if err != nil || len(listed) != 1 {
		t.Fatalf("list: %v", err)
	}
	wantCustomerReason(t, listed[0].FailureReason, "verify it again")
	if strings.Contains(listed[0].FailureReason, "keep trying") {
		t.Errorf("a detached domain reads %q", listed[0].FailureReason)
	}
}

func TestListDomains_ATextStoredBeforeIsNotShownUnlessItIsOurs(t *testing.T) {
	old := []string{
		"the CNAME of " + stuckHost + " could not be looked up: read udp " + internalDetail + ":53: i/o timeout",
		attemptFailedReason(stuckHost, "dial tcp "+internalDetail+":80: connect: connection refused"),
		`The certificate request has failed: order resource "a" in ` + internalDetail,
	}
	ours := []string{
		stuckHost + " has no CNAME; add one pointing at " + appHost,
		stuckHost + " has a CNAME to other.example.net, not " + appHost,
		`the CNAME of ` + stuckHost + ` points at "", not ` + appHost,
		"the route could not be written; verify again",
		notIssuedReason(stuckHost),
		notIssuedReason(stuckHost) + "; its CNAME must point at " + appHost,
	}
	for i, text := range append(old, ours...) {
		f := newDomainFixture(t)
		d := verified(t, f, stuckHost)
		if err := f.store.SetStatus(d.ID, apphost.DomainIssueFailed, text, 1, f.now); err != nil {
			t.Fatal(err)
		}
		listed, err := f.svc.List(context.Background(), f.app.ProjectID, f.app.ID)
		if err != nil || len(listed) != 1 {
			t.Fatalf("list: %v %+v", err, listed)
		}
		got := listed[0].FailureReason
		if i < len(old) {
			wantCustomerReason(t, got, "DNS record")
		} else if got != text {
			t.Errorf("our own sentence %q was read as %q", text, got)
		}
	}
}
