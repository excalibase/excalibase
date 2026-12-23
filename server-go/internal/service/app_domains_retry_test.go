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

const wedgedReason = "unexpected non-ACME API error: context deadline exceeded"

func erroredAttempt(created time.Time) k8s.CertificateState {
	return k8s.CertificateState{Since: created, AcmeError: wedgedReason, RequestName: "req-1", RequestUID: "uid-1", RequestCreated: created}
}

// cert-manager never retries an errored challenge, so the sweep deletes that attempt's request
// (cert-manager then starts a new order), at most once an hour, and says why meanwhile.
func TestSweep_AnErroredAcmeAttemptIsRetriedOnceAnHourAndTheReasonStays(t *testing.T) {
	f := newDomainFixture(t)
	d := verified(t, f, stuckHost)
	retries := func() int { return len(f.kube.RetriedRequests) }

	f.kube.DomainCerts[stuckHost] = erroredAttempt(f.now.Add(-20 * time.Minute))
	f.svc.Sweep(context.Background())
	got := f.store.status(d.ID)
	if got.Status != apphost.DomainIssueFailed || !strings.Contains(got.FailureReason, certificateSentence(wedgedReason)) {
		t.Fatalf("the reason must be visible at once: %+v", got)
	}
	if retries() != 0 {
		t.Fatalf("an attempt 20 minutes old was retried: %v", f.kube.RetriedRequests)
	}

	f.kube.DomainCerts[stuckHost] = erroredAttempt(f.now.Add(-61 * time.Minute))
	f.svc.Sweep(context.Background())
	if want := testDeployNamespace + "/req-1/uid-1"; retries() != 1 || f.kube.RetriedRequests[0] != want {
		t.Fatalf("retries = %v, want [%s]", f.kube.RetriedRequests, want)
	}

	// cert-manager made a new request, still pending: the reason of the last attempt stays.
	f.kube.DomainCerts[stuckHost] = k8s.CertificateState{Since: f.now.Add(-2 * time.Hour), RequestName: "req-2", RequestUID: "uid-2", RequestCreated: f.now}
	f.svc.Sweep(context.Background())
	got = f.store.status(d.ID)
	if got.Status != apphost.DomainIssueFailed || !strings.Contains(got.FailureReason, certificateSentence(wedgedReason)) || retries() != 1 {
		t.Fatalf("after the retry = %+v, retries %v", got, f.kube.RetriedRequests)
	}

	// it errors again; an hour after that request was made it is retried again, not before.
	f.kube.DomainCerts[stuckHost] = k8s.CertificateState{Since: f.now.Add(-2 * time.Hour), AcmeError: wedgedReason, RequestName: "req-2", RequestUID: "uid-2", RequestCreated: f.now}
	f.now = f.now.Add(59 * time.Minute)
	f.svc.Sweep(context.Background())
	if retries() != 1 {
		t.Fatalf("retried again after 59 minutes: %v", f.kube.RetriedRequests)
	}
	f.now = f.now.Add(2 * time.Minute)
	f.svc.Sweep(context.Background())
	if retries() != 2 {
		t.Fatalf("not retried an hour after the request: %v", f.kube.RetriedRequests)
	}

	f.kube.DomainCerts[stuckHost] = k8s.CertificateState{Ready: true}
	f.svc.Sweep(context.Background())
	if got := f.store.status(d.ID); got.Status != apphost.DomainActive || got.FailureReason != "" {
		t.Fatalf("once issued = %+v", got)
	}
}

// Control: an attempt that is merely pending, however old, is not touched.
func TestSweep_APendingAcmeAttemptIsNeverRetried(t *testing.T) {
	f := newDomainFixture(t)
	verified(t, f, stuckHost)
	f.kube.DomainCerts[stuckHost] = k8s.CertificateState{Since: f.now.Add(-48 * time.Hour), RequestName: "req-1", RequestUID: "uid-1", RequestCreated: f.now.Add(-48 * time.Hour)}
	f.svc.Sweep(context.Background())
	if len(f.kube.RetriedRequests) != 0 {
		t.Fatalf("a pending attempt was retried: %v", f.kube.RetriedRequests)
	}
}

// A request that could not be deleted is not a retry: the next pass tries again, the reason stays.
func TestSweep_AFailedRetryLeavesTheReasonAndTriesAgain(t *testing.T) {
	f := newDomainFixture(t)
	d := verified(t, f, stuckHost)
	f.kube.DomainCerts[stuckHost] = erroredAttempt(f.now.Add(-2 * time.Hour))
	f.kube.RetryRequestErr = errors.New("forbidden")
	f.svc.Sweep(context.Background())
	if got := f.store.status(d.ID); got.Status != apphost.DomainIssueFailed || !strings.Contains(got.FailureReason, certificateSentence(wedgedReason)) {
		t.Fatalf("status = %+v", got)
	}
	f.kube.RetryRequestErr = nil
	f.svc.Sweep(context.Background())
	if len(f.kube.RetriedRequests) != 2 {
		t.Fatalf("retries = %v, want a second try", f.kube.RetriedRequests)
	}
}

// A real failed order carries both cert-manager's cut-off Issuing=False/Failed text (Failure) and the
// errored challenge (AcmeError). The cause and the hourly retry must win over the cut-off text.
func TestSweep_ARealFailedOrderShowsItsCauseAndIsRetried(t *testing.T) {
	const cause = `Get "http://shop3.regress.test/.well-known/acme-challenge/x": dial tcp 10.0.0.1:5002: connect: connection refused`
	const cutOff = `The certificate request has failed to complete and will be retried: Failed to wait for order resource "app-shop3-1" to become ready: order is in "invalid" state: `
	f := newDomainFixture(t)
	d := verified(t, f, stuckHost)
	f.kube.DomainCerts[stuckHost] = k8s.CertificateState{Since: f.now.Add(-70 * time.Minute), Failure: cutOff, AcmeError: cause,
		RequestName: "req-1", RequestUID: "uid-1", RequestCreated: f.now.Add(-61 * time.Minute)}
	f.svc.Sweep(context.Background())
	if got := f.store.status(d.ID); got.Status != apphost.DomainIssueFailed || !strings.Contains(got.FailureReason, certificateUnreachable) || strings.Contains(got.FailureReason, "10.0.0.1") {
		t.Fatalf("reason = %+v, want what the challenge's cause means", got)
	}
	if want := testDeployNamespace + "/req-1/uid-1"; len(f.kube.RetriedRequests) != 1 || f.kube.RetriedRequests[0] != want {
		t.Fatalf("retries = %v, want [%s]", f.kube.RetriedRequests, want)
	}
}

// Control: with no errored challenge, cert-manager's own failure text decides the reason.
func TestSweep_AFailureWithoutAChallengeErrorIsReadFromCertManagersText(t *testing.T) {
	f := newDomainFixture(t)
	d := verified(t, f, stuckHost)
	f.kube.DomainCerts[stuckHost] = k8s.CertificateState{Since: f.now.Add(-70 * time.Minute), Failure: "rate limited",
		RequestName: "req-1", RequestUID: "uid-1", RequestCreated: f.now.Add(-61 * time.Minute)}
	f.svc.Sweep(context.Background())
	if got := f.store.status(d.ID); got.FailureReason != certificateRateLimited || len(f.kube.RetriedRequests) != 0 {
		t.Fatalf("status = %+v retries %v", got, f.kube.RetriedRequests)
	}
}
