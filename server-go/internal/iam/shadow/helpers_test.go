package shadow

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/features"
	"github.com/excalibase/provisioning-poc/internal/iam"
	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
)

// aRoute is a request path for an org route, which the decision resolves from the platform store.
const (
	aRoute   = "/api/orgs/org-a/"
	aPattern = "/api/orgs/{orgId}/"
)

// recorded collects what the shadow check reports.
type recorded struct {
	mu      sync.Mutex
	results []Result
}

func (r *recorded) add(result Result) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.results = append(r.results, result)
}

func (r *recorded) all() []Result {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Result(nil), r.results...)
}

func (r *recorded) ofKind(kind Kind) int {
	count := 0
	for _, result := range r.all() {
		if result.Kind == kind {
			count++
		}
	}
	return count
}

// directory is a platform store the test can make slow, broken or fatal.
type directory struct {
	mu    sync.Mutex
	calls int
	hold  chan struct{}
	err   error
	boom  bool
	noOrg bool
}

func (d *directory) enter(ctx context.Context) error {
	d.mu.Lock()
	d.calls++
	hold, err, boom := d.hold, d.err, d.boom
	d.mu.Unlock()
	if boom {
		panic("the platform store blew up")
	}
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return err
}

func (d *directory) callCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls
}

func (d *directory) FindOrgByID(ctx context.Context, id string) (*domain.Org, error) {
	if err := d.enter(ctx); err != nil {
		return nil, err
	}
	if d.noOrg {
		return nil, nil
	}
	return &domain.Org{ID: id}, nil
}

func (d *directory) FindProject(ctx context.Context, _ string) (*domain.Project, error) {
	return nil, d.enter(ctx)
}

func (d *directory) ProjectForDatabase(ctx context.Context, _ string) (*domain.Project, error) {
	return nil, d.enter(ctx)
}

func (d *directory) DatabaseKey(ctx context.Context, _ string) (string, bool, error) {
	return "", false, d.enter(ctx)
}

func (d *directory) Attachments(ctx context.Context, _, _ string) ([]iam.Attachment, error) {
	return nil, d.enter(ctx)
}

func (d *directory) PolicyDocument(ctx context.Context, _, _ string, _ int) ([]byte, error) {
	return nil, d.enter(ctx)
}

var errDown = sql.ErrConnDone

func flagsOn(on bool) features.Flags {
	if on {
		return features.NewStatic(features.IAMShadow)
	}
	return features.NewStatic()
}

// shadowOver is a shadow check over the directory, reporting into got.
func shadowOver(on bool, dir *directory, got *recorded, tune func(*Options)) *Shadow {
	options := Options{Flags: flagsOn(on), Directory: dir, Grants: dir, Observe: got.add}
	if tune != nil {
		tune(&options)
	}
	return New(options)
}

// served mounts the handler on the route table's own pattern for aRoute, with
// the recoverer a production router has above the shadow check, and the
// credential the auth middleware would have left.
func served(shadow *Shadow, user *domain.User, handler http.HandlerFunc) http.Handler {
	router := chi.NewRouter()
	router.Use(chimw.Recoverer)
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := auth.SetToken(auth.SetUser(r.Context(), user), &domain.AccessToken{Scopes: auth.ScopeSession})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	})
	if shadow != nil {
		router.Use(shadow.Middleware)
	}
	router.Get(aPattern, handler)
	return router
}

type answer struct {
	status int
	header http.Header
	body   string
}

// answerOf is what a client reads over a real connection, which is where the
// server decides on content type, length and framing.
func answerOf(handler http.Handler) answer {
	server := httptest.NewServer(handler)
	defer server.Close()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Get(server.URL + aRoute)
	if err != nil {
		return answer{status: -1, body: err.Error()}
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	response.Header.Del("Date")
	return answer{status: response.StatusCode, header: response.Header, body: string(body)}
}

func aMember() *domain.User { return &domain.User{ID: "usr-1", Role: "user", Active: true} }

// eventually waits for a condition that a goroutine of the server makes true.
func eventually(t *testing.T, what string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
