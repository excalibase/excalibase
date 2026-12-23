package service

import (
	"context"
	"errors"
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

var causeCases = []struct{ name, raw, want string }{
	{"dns", `failed to perform self check GET request: Get "http://x/": dial tcp: lookup x on ` + internalDetail + `:53: no such host`, "DNS record"},
	{"caa", "acme: urn:ietf:params:acme:error:caa: CAA record for x prevents issuance", "CAA record"},
	{"rate", "429 urn:ietf:params:acme:error:rateLimited: too many failed authorizations", "too many requests"},
	{"unreachable", `Get "http://x/.well-known/acme-challenge/t": dial tcp ` + internalDetail + `:80: connect: connection refused`, "port 80"},
	{"other", `Failed to wait for order resource "app-x-1" in namespace ` + internalDetail + ` to become ready`, "could not be issued"},
	{"edge", "the edge serves no valid certificate for x yet: dial tcp " + internalDetail + ":443: connect: connection refused", "could not be issued"},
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
				listed, err := f.svc.List(f.app.ProjectID, f.app.ID)
				if err != nil || len(listed) != 1 || listed[0].FailureReason != got.FailureReason {
					t.Fatalf("read back %v %+v, want %q", err, listed, got.FailureReason)
				}
			})
		}
	}
}

func TestHostCertificate_AFailureShowsOurSentence(t *testing.T) {
	for _, cause := range causeCases {
		f := newDomainFixture(t)
		f.kube.HostCerts = map[string]k8s.CertificateState{testDeployNamespace + "/" + f.app.Name: {Failure: cause.raw}}
		view, err := f.svc.HostCertificate(context.Background(), f.app.ProjectID, f.app.ID)
		if err != nil {
			t.Fatal(err)
		}
		wantCustomerReason(t, view.FailureReason, cause.want)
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
		listed, err := f.svc.List(f.app.ProjectID, f.app.ID)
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
