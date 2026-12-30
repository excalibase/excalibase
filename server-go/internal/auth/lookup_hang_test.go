package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

type silentTokens struct{ release chan struct{} }

func (s silentTokens) FindByTokenHash(context.Context, string) (*domain.AccessToken, error) {
	<-s.release
	return nil, nil
}

func (s silentTokens) FindUserByID(context.Context, string) (*domain.User, error) { return nil, nil }

// EXC-1368: every bearer call passes this read, a function call included.
func TestAuthenticate_AServerThatStopsTalkingIsUnavailable(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	answered := make(chan error, 1)
	go func() {
		_, err := authenticate(context.Background(), silentTokens{release}, "hash")
		answered <- err
	}()
	select {
	case err := <-answered:
		if !storage.IsUnavailable(err) {
			t.Fatalf("got %v, want unavailable", err)
		}
	case <-time.After(lookupTimeout + 3*time.Second):
		t.Fatal("no answer")
	}
}

// frozenReads answers nothing from the reads it is told to hold, and ignores its context as lib/pq does.
type frozenReads struct {
	silentTokens
	token *domain.AccessToken
}

func (f frozenReads) FindByTokenHash(context.Context, string) (*domain.AccessToken, error) {
	return f.token, nil
}

func (f frozenReads) FindUserByID(context.Context, string) (*domain.User, error) {
	if f.token != nil && f.token.UserID == "slow-user" {
		<-f.release
	}
	return &domain.User{ID: "u", Active: true}, nil
}

func (f frozenReads) FindByAccessKeyID(context.Context, string) (*domain.AccessToken, error) {
	<-f.release
	return nil, nil
}

func (f frozenReads) FindServiceAccountKeyByID(context.Context, string) (*domain.ServiceAccountKey, error) {
	<-f.release
	return nil, nil
}

func (f frozenReads) TouchTokenLastUsed(context.Context, string, time.Time) error {
	<-f.release
	return nil
}

func (f frozenReads) SecondStepEnrolled(context.Context, string) (bool, error) {
	<-f.release
	return false, nil
}

func answerWithin(t *testing.T, limit time.Duration, handler http.Handler, r *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	w, done := httptest.NewRecorder(), make(chan struct{})
	go func() { defer close(done); handler.ServeHTTP(w, r) }()
	select {
	case <-done:
		return w
	case <-time.After(limit):
		t.Fatalf("no answer in %s", limit)
		return nil
	}
}

func TestExtractAuth_EveryCredentialReadNobodyAnswersIs503(t *testing.T) {
	accessKey, err := GenerateAccessKey()
	if err != nil {
		t.Fatal(err)
	}
	accountKey, err := GenerateServiceAccountKey()
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		raw   string
		token *domain.AccessToken
	}{
		"access key":          {raw: accessKey.Raw},
		"service account key": {raw: accountKey.Raw},
		"the user of a token": {raw: "session", token: &domain.AccessToken{UserID: "slow-user"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := frozenReads{silentTokens{make(chan struct{})}, c.token}
			t.Cleanup(func() { close(f.release) })
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			r.Header.Set("Authorization", "Bearer "+c.raw)
			w := answerWithin(t, 6*time.Second, ExtractAuthWithServiceAccounts(f, nil, nil, f)(http.NotFoundHandler()), r)
			if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
				t.Errorf("%d %q, want 503 with Retry-After", w.Code, w.Header().Get("Retry-After"))
			}
		})
	}
}

// The stamp is bookkeeping: the request goes on without it.
func TestExtractAuth_ALastUsedWriteNobodyAnswersDoesNotHoldTheRequest(t *testing.T) {
	f := frozenReads{silentTokens{make(chan struct{})}, &domain.AccessToken{UserID: "u"}}
	defer close(f.release)
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Authorization", "Bearer session")
	ok := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
	if w := answerWithin(t, time.Second, ExtractAuth(f)(ok), r); w.Code != http.StatusOK {
		t.Errorf("got %d, want 200", w.Code)
	}
}

func TestRequireStaffSecondStep_AnEnrolmentReadNobodyAnswersIs503(t *testing.T) {
	f := frozenReads{silentTokens: silentTokens{make(chan struct{})}}
	defer close(f.release)
	r := httptest.NewRequest(http.MethodGet, "/api/orgs/", nil)
	r = r.WithContext(SetUser(r.Context(), &domain.User{ID: "staff", Role: "platform_admin", Active: true}))
	w := answerWithin(t, 6*time.Second, RequireStaffSecondStep(true, f, nil)(http.NotFoundHandler()), r)
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("got %d, want 503", w.Code)
	}
}
