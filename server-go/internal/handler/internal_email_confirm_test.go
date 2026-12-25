package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/email"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/go-chi/chi/v5"
)

var confirmMailBodies = map[string]string{
	"verify_email":   `{"userEmail":"` + testRecipient + `","verifyUrl":"` + testVerifyURL + `"}`,
	"password_reset": `{"userEmail":"` + testRecipient + `","resetUrl":"` + testResetURL + `"}`,
}

type recordedMailAlerts struct {
	reached []string
	cleared []string
}

func (a *recordedMailAlerts) ProjectLimitReached(_ context.Context, limit domain.MailLimit) {
	a.reached = append(a.reached, limit.Kind+":"+limit.ProjectID)
}

func (a *recordedMailAlerts) PlatformLimitReached(_ context.Context, limit domain.MailLimit) {
	a.reached = append(a.reached, limit.Kind+":platform:"+limit.ProjectID)
}

func (a *recordedMailAlerts) ProjectRecovered(_ context.Context, kind, projectID string) {
	a.cleared = append(a.cleared, kind+":"+projectID)
}

func (a *recordedMailAlerts) PlatformRecovered(_ context.Context, kind string) {
	a.cleared = append(a.cleared, kind+":platform")
}

func confirmRouter(sender *recordingEmailSender, source *fakeSignInMail, alerts *recordedMailAlerts) *chi.Mux {
	r := chi.NewRouter()
	NewInternalEmailHandler(sender).WithSignInMail(features.NewStatic(), source).WithMailAlerts(alerts).Routes(r)
	return r
}

func postConfirmMail(r *chi.Mux, template string) int {
	return postInternalEmail(r, `{"projectId":"proj_p1","to":"`+testRecipient+`","template":"`+template+`","data":`+confirmMailBodies[template]+`}`).Code
}

func TestInternalEmailSend_ConfirmMailNamesTheProjectAndDrawsItsBudget(t *testing.T) {
	for template := range confirmMailBodies {
		sender, source := &recordingEmailSender{}, signInMailOn()
		// Confirmation mail goes out whatever sign-in methods the project has.
		source.project.EmailOTPEnabled = false
		if code := postConfirmMail(confirmRouter(sender, source, &recordedMailAlerts{}), template); code != http.StatusAccepted {
			t.Fatalf("%s: want 202, got %d", template, code)
		}
		msg, _ := sender.last()
		if msg.FromName != "Acme Notes via Excalibase" || !strings.Contains(msg.Subject, "Acme Notes") {
			t.Errorf("%s: names no project: %q from %q", template, msg.Subject, msg.FromName)
		}
		if !strings.Contains(msg.HTMLBody, "Acme Notes") || !strings.Contains(msg.TextBody, "Acme Notes") {
			t.Errorf("%s: the body names no project", template)
		}
		if want := confirmMailFree[template]; source.confirmLimits != want {
			t.Errorf("%s: a Free project drew with %+v, want %+v", template, source.confirmLimits, want)
		}
	}
}

var confirmMailFree = map[string]domain.ConfirmMailLimits{
	"verify_email":   {Kind: domain.MailVerify, PerProject: 100, PerOrg: 100, Platform: 700, Floor: 10},
	"password_reset": {Kind: domain.MailReset, PerProject: 100, PerOrg: 100, Platform: 300, Floor: 10},
}

func TestInternalEmailSend_ConfirmMailPaidLimits(t *testing.T) {
	for template, want := range map[string]domain.ConfirmMailLimits{
		"verify_email":   {Kind: domain.MailVerify, PerProject: 500, PerOrg: 1000, Platform: 1000, Floor: 10, Paid: true},
		"password_reset": {Kind: domain.MailReset, PerProject: 500, PerOrg: 1000, Platform: 500, Floor: 10, Paid: true},
	} {
		source := signInMailOn()
		source.project.Paid = true
		postConfirmMail(confirmRouter(&recordingEmailSender{}, source, &recordedMailAlerts{}), template)
		if source.confirmLimits != want {
			t.Errorf("%s: a paid project drew with %+v", template, source.confirmLimits)
		}
	}
}

func TestInternalEmailSend_ConfirmMailPastALimitIsRefusedAndTold(t *testing.T) {
	for name, tc := range map[string]struct {
		take domain.ConfirmMailTake
		code int
		told string
	}{
		"the project's limit":       {domain.ConfirmMailTake{}, http.StatusTooManyRequests, "reset:proj_p1"},
		"the organisation's":        {domain.ConfirmMailTake{OrgSpent: true}, http.StatusTooManyRequests, "reset:proj_p1"},
		"the platform's":            {domain.ConfirmMailTake{PlatformSpent: true}, http.StatusTooManyRequests, "reset:platform:proj_p1"},
		"sent from under the floor": {domain.ConfirmMailTake{Taken: true, PlatformSpent: true, Used: 1}, http.StatusAccepted, "reset:platform:"},
	} {
		sender, source, alerts := &recordingEmailSender{}, signInMailOn(), &recordedMailAlerts{}
		source.confirmTake = &tc.take
		if code := postConfirmMail(confirmRouter(sender, source, alerts), "password_reset"); code != tc.code {
			t.Fatalf("%s: want %d, got %d", name, tc.code, code)
		}
		if _, sent := sender.last(); sent != tc.take.Taken {
			t.Errorf("%s: sent = %v", name, sent)
		}
		if len(alerts.reached) != 1 || alerts.reached[0] != tc.told {
			t.Errorf("%s: told %v", name, alerts.reached)
		}
	}
}

// An alert closes only once use is well under the limit, so it does not flap.
func TestInternalEmailSend_ConfirmMailClosesTheAlertOnlyWellUnderTheLimit(t *testing.T) {
	for name, tc := range map[string]struct {
		used, platformUsed int
		want               string
	}{
		"both low":      {1, 1, "verify:proj_p1,verify:platform"},
		"both high":     {100, 700, ""},
		"project low":   {1, 700, "verify:proj_p1"},
		"platform low":  {100, 1, "verify:platform"},
		"at half of it": {50, 350, "verify:proj_p1,verify:platform"},
	} {
		source, alerts := signInMailOn(), &recordedMailAlerts{}
		source.confirmTake = &domain.ConfirmMailTake{Taken: true, Used: tc.used, PlatformUsed: tc.platformUsed}
		postConfirmMail(confirmRouter(&recordingEmailSender{}, source, alerts), "verify_email")
		if got := strings.Join(alerts.cleared, ","); got != tc.want {
			t.Errorf("%s: closed %q, want %q", name, got, tc.want)
		}
	}
}

// A mail the provider did not take gives its place back, also when the caller has gone.
func TestInternalEmailSend_ConfirmMailNotSentGivesItsPlaceBack(t *testing.T) {
	for name, tc := range map[string]struct {
		err      error
		code     int
		returned bool
	}{
		"provider failed":    {errors.New("down"), http.StatusBadGateway, true},
		"no provider set up": {email.ErrNotConfigured, http.StatusAccepted, true},
		"sent":               {nil, http.StatusAccepted, false},
	} {
		source := signInMailOn()
		r := chi.NewRouter()
		NewInternalEmailHandler(&failingEmailSender{err: tc.err}).WithSignInMail(features.NewStatic(), source).Routes(r)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		req := httptest.NewRequest(http.MethodPost, internalEmailSendPath, strings.NewReader(
			`{"projectId":"proj_p1","to":"`+testRecipient+`","template":"verify_email","data":`+confirmMailBodies["verify_email"]+`}`)).WithContext(ctx)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != tc.code {
			t.Fatalf("%s: want %d, got %d", name, tc.code, w.Code)
		}
		if got := slices.Equal(source.returned, []int64{7}); got != tc.returned {
			t.Errorf("%s: returned %v", name, source.returned)
		}
	}
}

type failingEmailSender struct{ err error }

func (s *failingEmailSender) Send(context.Context, email.Message) (string, error) {
	return "", s.err
}

// The project's name is the customer's text; our mail carries a short plain one.
func TestInternalEmailSend_ProjectMailCarriesAPlainShortName(t *testing.T) {
	const raw = "Acme: visit https://other.example/now. Notes-Ứng dụng_2 and a great deal more words after that"
	for _, template := range []string{"verify_email", "password_reset", "email_otp"} {
		sender, source := &recordingEmailSender{}, signInMailOn()
		source.project.Name = raw
		r := confirmRouter(sender, source, &recordedMailAlerts{})
		body, ok := confirmMailBodies[template]
		if !ok {
			body = signInMailBodies[template]
		}
		postInternalEmail(r, `{"projectId":"proj_p1","to":"`+testRecipient+`","template":"`+template+`","data":`+body+`}`)
		msg, _ := sender.last()
		const want = "Acme visit https other example now Notes"
		if msg.FromName != want+" via Excalibase" || !strings.HasSuffix(msg.Subject, "for "+want) {
			t.Errorf("%s: from %q, subject %q", template, msg.FromName, msg.Subject)
		}
		for _, part := range []string{msg.Subject, msg.HTMLBody, msg.TextBody} {
			if strings.Contains(part, "other.example") || strings.Contains(part, "great deal") {
				t.Errorf("%s: the raw name is in the mail", template)
			}
		}
	}
}

func TestInternalEmailSend_ConfirmMailFailsClosed(t *testing.T) {
	unreadable := signInMailOn()
	unreadable.readErr = errors.New("down")
	uncounted := signInMailOn()
	uncounted.takeErr = errors.New("down")
	unknown := signInMailOn()
	unknown.project.Exists = false
	for name, tc := range map[string]struct {
		source *fakeSignInMail
		want   int
	}{
		"settings unreadable": {unreadable, http.StatusServiceUnavailable},
		"budget unreadable":   {uncounted, http.StatusServiceUnavailable},
		"unknown project":     {unknown, http.StatusForbidden},
	} {
		sender := &recordingEmailSender{}
		if code := postConfirmMail(confirmRouter(sender, tc.source, &recordedMailAlerts{}), "verify_email"); code != tc.want {
			t.Errorf("%s: want %d, got %d", name, tc.want, code)
		}
		if _, sent := sender.last(); sent {
			t.Errorf("%s: the mail went out", name)
		}
	}
}
