package abusetriage

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

const testSignal = "relay_symmetry"

type fakeNotifier struct {
	findings []Finding
	err      error
}

func (f *fakeNotifier) HighSeverity(_ context.Context, finding Finding) error {
	f.findings = append(f.findings, finding)
	return f.err
}

func routerWith(store Store, notifier Notifier) http.Handler {
	return newRouterWith(store, notifier)
}

func postReport(t *testing.T, store *fakeStore, notifier Notifier, mutate func(*Report)) int {
	t.Helper()
	report := validReport()
	if mutate != nil {
		mutate(&report)
	}
	return call(routerWith(store, notifier), http.MethodPost, reportPath, report).Code
}

func TestNotify_OnlyAHighConfidenceAbuseVerdictSendsOne(t *testing.T) {
	notifier := &fakeNotifier{}
	if code := postReport(t, &fakeStore{saved: Saved{ID: 5, Signal: testSignal}}, notifier, nil); code != http.StatusCreated {
		t.Fatalf("code %d", code)
	}
	if len(notifier.findings) != 1 {
		t.Fatalf("want one notification, got %d", len(notifier.findings))
	}
	got := notifier.findings[0]
	if got.Signal != testSignal || got.Family != "vless-ws" || got.ReviewID != 7 || got.ReportID != 5 {
		t.Fatalf("finding %+v", got)
	}
}

func TestNotify_NothingElseSendsOne(t *testing.T) {
	cases := map[string]func(*Report){
		"medium confidence": func(r *Report) { r.Confidence = ConfidenceMedium },
		"low confidence":    func(r *Report) { r.Confidence = ConfidenceLow },
		"likely legit":      func(r *Report) { r.Verdict = VerdictLikelyLegit },
		"unclear":           func(r *Report) { r.Verdict = VerdictUnclear },
		"name search only":  func(r *Report) { r.Basis = BasisNameSearch },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			notifier := &fakeNotifier{}
			postReport(t, &fakeStore{saved: Saved{ID: 5, Signal: testSignal}}, notifier, mutate)
			if len(notifier.findings) != 0 {
				t.Fatalf("sent %d for %s", len(notifier.findings), name)
			}
		})
	}
}

func TestNotify_ARetriedReportDoesNotSendAgain(t *testing.T) {
	notifier := &fakeNotifier{}
	postReport(t, &fakeStore{saved: Saved{ID: 5, Signal: testSignal, Duplicate: true}}, notifier, nil)
	if len(notifier.findings) != 0 {
		t.Fatal("a duplicate must not mail again")
	}
}

func TestNotify_ARefusedReportSendsNothing(t *testing.T) {
	for _, err := range []error{ErrNotOpen, ErrDailyCap, ErrNotFound} {
		notifier := &fakeNotifier{}
		postReport(t, &fakeStore{saveErr: err}, notifier, nil)
		if len(notifier.findings) != 0 {
			t.Fatalf("%v sent a mail", err)
		}
	}
}

func TestNotify_AFailedMailNeverFailsTheStoredReport(t *testing.T) {
	notifier := &fakeNotifier{err: errors.New("resend down")}
	if code := postReport(t, &fakeStore{saved: Saved{ID: 5, Signal: testSignal}}, notifier, nil); code != http.StatusCreated {
		t.Fatalf("the report is stored; got %d", code)
	}
}

func TestNotify_NoNotifierIsFine(t *testing.T) {
	if code := postReport(t, &fakeStore{saved: Saved{ID: 5, Signal: testSignal}}, nil, nil); code != http.StatusCreated {
		t.Fatalf("code %d", code)
	}
}

type slowNotifier struct{ deadline bool }

func (s *slowNotifier) HighSeverity(ctx context.Context, _ Finding) error {
	_, s.deadline = ctx.Deadline()
	return nil
}

func TestNotify_TheMailIsBoundedInTime(t *testing.T) {
	notifier := &slowNotifier{}
	postReport(t, &fakeStore{saved: Saved{ID: 5, Signal: testSignal}}, notifier, nil)
	if !notifier.deadline {
		t.Fatal("a slow mail sender must not hold the agent's request open")
	}
}
