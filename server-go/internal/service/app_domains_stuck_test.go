package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/k8s"
)

const stuckHost = "shop.example.com"

// cert-manager keeps a challenge that Let's Encrypt cannot reach pending for ever, with nothing on the
// Certificate that says failed. The person must not be left reading "issuing" for weeks.
func TestSweep_ACertificateStillNotIssuedSaysWhyAfterAWhile(t *testing.T) {
	f := newDomainFixture(t)
	d := verified(t, f, stuckHost)

	f.kube.DomainCerts[stuckHost] = k8s.CertificateState{Since: f.now.Add(-5 * time.Minute)}
	f.svc.Sweep(context.Background())
	if got := f.store.status(d.ID); got.Status != apphost.DomainIssuing || got.FailureReason != "" {
		t.Fatalf("five minutes in = %+v", got)
	}

	f.kube.DomainCerts[stuckHost] = k8s.CertificateState{Since: f.now.Add(-time.Hour)}
	f.svc.Sweep(context.Background())
	got := f.store.status(d.ID)
	if got.Status != apphost.DomainIssueFailed {
		t.Fatalf("an hour in = %+v", got)
	}
	for _, want := range []string{stuckHost, appHost, "port 80", "keep trying"} {
		if !strings.Contains(got.FailureReason, want) {
			t.Errorf("the reason must say %q: %s", want, got.FailureReason)
		}
	}
	if len(f.hostsSynced()) != 1 {
		t.Fatal("the domain stays routed, so a later attempt can still succeed")
	}

	f.kube.DomainCerts[stuckHost] = k8s.CertificateState{Ready: true}
	f.svc.Sweep(context.Background())
	if got := f.store.status(d.ID); got.Status != apphost.DomainActive || got.FailureReason != "" {
		t.Fatalf("once issued = %+v", got)
	}
}

// DNS that moves away is warned about for days before the route is taken; the warning must still be
// there when the person looks, not only until the next minute's pass.
func TestSweep_TheCNAMEWarningStaysUntilTheNextCheck(t *testing.T) {
	for name, cert := range map[string]k8s.CertificateState{"issued": {Ready: true}, "not issued": {}} {
		f := newDomainFixture(t)
		d := verified(t, f, stuckHost)
		f.kube.DomainCerts[stuckHost] = cert
		f.svc.Sweep(context.Background())
		f.dns.point(stuckHost, "elsewhere.example.net")
		f.now = f.now.Add(apphost.DomainRecheckInterval + time.Minute)
		f.svc.Sweep(context.Background())
		for range 2 {
			f.now = f.now.Add(time.Minute)
			f.svc.Sweep(context.Background())
			if got := f.store.status(d.ID); !strings.Contains(got.FailureReason, "elsewhere") {
				t.Errorf("%s: the warning is gone: %+v", name, got)
			}
		}
		f.dns.point(stuckHost, appHost)
		f.now = f.now.Add(apphost.DomainRecheckInterval + time.Minute)
		f.svc.Sweep(context.Background())
		f.svc.Sweep(context.Background())
		if got := f.store.status(d.ID); strings.Contains(got.FailureReason, "elsewhere") || got.ConsecutiveFailures != 0 {
			t.Errorf("%s: DNS is right again, yet %+v", name, got)
		}
	}
}

type deadlineRuntime struct {
	AppRuntime
	bounded bool
}

func (r *deadlineRuntime) AppDomainCertificate(ctx context.Context, _, _, _ string) (k8s.CertificateState, error) {
	_, r.bounded = ctx.Deadline()
	return k8s.CertificateState{Ready: true}, nil
}

// One API call that never answers must not stop every other domain's sweep.
func TestSweep_BoundsTheWorkOnEachDomain(t *testing.T) {
	f := newDomainFixture(t)
	verified(t, f, stuckHost)
	runtime := &deadlineRuntime{AppRuntime: f.kube}
	f.svc.runtime = runtime
	f.svc.Sweep(context.Background())
	if !runtime.bounded {
		t.Fatal("the certificate was read without a deadline")
	}
}
