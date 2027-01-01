package imagedigest

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/excalibase/provisioning-poc/internal/apphost"
	"github.com/excalibase/provisioning-poc/internal/publicaddr"
)

// moodyRegistry answers as real does, except the question numbered at, which gets mood instead.
type moodyRegistry struct {
	real http.Handler
	mood func(http.ResponseWriter, *http.Request)
	from int // the first question in a bad mood
	bad  int // how many are

	mu    sync.Mutex
	asked []string
}

func (m *moodyRegistry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	n := len(m.asked)
	m.asked = append(m.asked, r.Method+" "+r.URL.Path)
	m.mu.Unlock()
	if n >= m.from && n < m.from+m.bad {
		m.mood(w, r)
		return
	}
	m.real.ServeHTTP(w, r)
}

func (m *moodyRegistry) questions() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.asked)
}

const testTry = 150 * time.Millisecond

func quickPatience() patience {
	return patience{tries: []time.Duration{testTry, testTry, testTry}, pause: time.Millisecond, total: 5 * time.Second}
}

func silent(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }

// stopsHalfway sends one byte of its answer; a HEAD has no body to stop in, so there it stays silent.
func stopsHalfway(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodHead {
		silent(w, r)
		return
	}
	w.Header().Set("Content-Length", "100")
	_, _ = w.Write([]byte("{"))
	w.(http.Flusher).Flush()
	<-r.Context().Done()
}

func hangsUp(w http.ResponseWriter, _ *http.Request) {
	conn, _, _ := w.(http.Hijacker).Hijack()
	_ = conn.Close()
}

func answers(status int) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }
}

func moody(t *testing.T, m *moodyRegistry) (string, *Resolver) {
	t.Helper()
	server := httptest.NewServer(m)
	t.Cleanup(server.Close)
	resolver := newResolver(server.Client(), true)
	resolver.patience = quickPatience()
	return strings.TrimPrefix(server.URL, "http://"), resolver
}

// lookup is one thing a deploy asks a registry, and the registry that knows the answer.
type registryLookup struct {
	real http.Handler
	ask  func(r *Resolver, host string) error
}

func lookups(t *testing.T) map[string]registryLookup {
	t.Helper()
	image := newBlobRegistry()
	imageWithVolumes(t, image, true, "/data")
	private := &fakeRegistry{manifests: map[string]string{"acme/web:v1": testDigest}, user: "ci", password: "s3cret"}
	return map[string]registryLookup{
		"volumes": {image, func(r *Resolver, host string) error {
			_, _, err := r.Volumes(context.Background(), host+"/acme/web:v1", nil)
			return err
		}},
		"resolve with a token": {private.handler(), func(r *Resolver, host string) error {
			_, err := r.Resolve(context.Background(), host+"/acme/web:v1", &apphost.RegistryCredential{Username: "ci", Password: "s3cret"})
			return err
		}},
	}
}

// EXC-1468: whichever question of a lookup the registry is slow for, it is asked again. The questions are counted on the
// wire, so one added later is in the test by itself.
func TestEveryQuestionToARegistryHasASecondTry(t *testing.T) {
	moods := map[string]func(http.ResponseWriter, *http.Request){
		"silent": silent, "stops halfway": stopsHalfway, "hangs up": hangsUp, "answers 503": answers(http.StatusServiceUnavailable),
	}
	for what, lookup := range lookups(t) {
		calm := &moodyRegistry{real: lookup.real}
		host, resolver := moody(t, calm)
		if err := lookup.ask(resolver, host); err != nil || calm.questions() < 3 {
			t.Fatalf("%s from a calm registry: %v after %v", what, err, calm.asked)
		}
		for mood, answer := range moods {
			for question := range calm.asked {
				registry := &moodyRegistry{real: lookup.real, mood: answer, from: question, bad: 2}
				host, resolver := moody(t, registry)
				if err := lookup.ask(resolver, host); err != nil {
					t.Errorf("%s, %s twice at %s: %v", what, mood, calm.asked[question], err)
				}
			}
		}
	}
}

func TestARegistryThatNeverAnswersIsGivenUpOn(t *testing.T) {
	for what, lookup := range lookups(t) {
		registry := &moodyRegistry{real: lookup.real, mood: silent, bad: 1000}
		host, resolver := moody(t, registry)
		if err := lookup.ask(resolver, host); !errors.Is(err, ErrUnavailable) || registry.questions() != 3 {
			t.Errorf("%s: %v after %d tries, want ErrUnavailable after 3", what, err, registry.questions())
		}
		resolver.patience.total = 2 * testTry
		started := time.Now()
		if err := lookup.ask(resolver, host); !errors.Is(err, ErrUnavailable) || time.Since(started) > 4*testTry {
			t.Errorf("%s: %v after %s, want the total time to end it", what, err, time.Since(started))
		}
	}
}

// A refusal is told at once: asking a registry that limits us again makes the limit last longer.
func TestARefusalIsNotAskedAgain(t *testing.T) {
	for status, want := range map[int]error{http.StatusTooManyRequests: ErrRateLimited, http.StatusNotFound: ErrNotFound, http.StatusForbidden: ErrDenied} {
		for what, lookup := range lookups(t) {
			registry := &moodyRegistry{real: lookup.real, mood: answers(status), bad: 1000}
			host, resolver := moody(t, registry)
			if err := lookup.ask(resolver, host); !errors.Is(err, want) || registry.questions() != 1 {
				t.Errorf("%s, %d: %v after %d questions, want %v after one", what, status, err, registry.questions(), want)
			}
		}
	}
}

func TestAnAddressThatCannotAnswerIsNotTriedAgain(t *testing.T) {
	for name, err := range map[string]error{"no such host": &net.DNSError{IsNotFound: true}, "a private address": publicaddr.ErrInternalAddress} {
		if worthAnother(nil, err) {
			t.Errorf("%s: %v is tried again", name, err)
		}
	}
}

func TestACancelledLookupStopsAtOnce(t *testing.T) {
	registry := &moodyRegistry{real: http.NotFoundHandler(), mood: silent, bad: 1000}
	host, resolver := moody(t, registry)
	ctx, cancel := context.WithTimeout(context.Background(), testTry/3)
	defer cancel()
	if _, err := resolver.Resolve(ctx, host+"/acme/web:v1", nil); err == nil || registry.questions() != 1 {
		t.Fatalf("%v after %d questions", err, registry.questions())
	}
}

// Slow and steady works today: one answer of up to 15 seconds.
func TestTheLimitsLeaveRoomForASlowRegistry(t *testing.T) {
	p := registryPatience
	if p.tries[1] < 15*time.Second || p.tries[0]+p.pause+p.tries[1] > p.total {
		t.Fatalf("a registry that needs 15 s is given up on: %+v", p)
	}
}

// Two deploys share one resolver: one slow moment of the registry must not fail either of them.
func TestTwoLookupsAtOnceEachGetTheirSecondTry(t *testing.T) {
	lookup := lookups(t)["volumes"]
	registry := &moodyRegistry{real: lookup.real, mood: silent, bad: 2}
	host, resolver := moody(t, registry)
	failed := make(chan error, 2)
	for range 2 {
		go func() { failed <- lookup.ask(resolver, host) }()
	}
	for range 2 {
		if err := <-failed; err != nil {
			t.Error(err)
		}
	}
}

// An answer is held in memory to be sure it is whole, so only as much of it as is accepted.
func TestAHugeAnswerIsReadOnlyToItsBound(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, 3*maxImageDocument))
	}))
	t.Cleanup(server.Close)
	answer, err := withSecondTry(server.Client(), registryPatience).Get(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer answer.Body.Close()
	if read, err := io.Copy(io.Discard, answer.Body); err != nil || read != maxImageDocument+1 {
		t.Fatalf("%d bytes were kept (%v), want %d", read, err, maxImageDocument+1)
	}
}

func TestACancelDuringThePauseEndsTheWait(t *testing.T) {
	registry := &moodyRegistry{real: http.NotFoundHandler(), mood: answers(http.StatusServiceUnavailable), bad: 1000}
	host, resolver := moody(t, registry)
	resolver.patience.pause = time.Minute
	ctx, cancel := context.WithTimeout(context.Background(), testTry)
	defer cancel()
	started := time.Now()
	if _, err := resolver.Resolve(ctx, host+"/acme/web:v1", nil); err == nil || time.Since(started) > 10*testTry {
		t.Fatalf("%v after %s", err, time.Since(started))
	}
}

// The client ends by itself too, so a caller that sets no time of its own is not held.
func TestTheClientItselfGivesUpAfterTheTotalTime(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(silent))
	t.Cleanup(server.Close)
	p := patience{tries: []time.Duration{time.Minute}, total: testTry}
	started := time.Now()
	answer, err := withSecondTry(server.Client(), p).Get(server.URL)
	if err == nil {
		_ = answer.Body.Close()
	}
	if err == nil || time.Since(started) > 10*testTry {
		t.Fatalf("%v after %s", err, time.Since(started))
	}
}

func TestARegistryNobodyHasIsTheImagesNameAndNotAnOutage(t *testing.T) {
	nobody := &net.DNSError{IsNotFound: true}
	for name, c := range map[string]struct {
		err  error
		want error
	}{
		"no such host":               {nobody, ErrNoSuchRegistry},
		"the name server is silent":  {&net.DNSError{IsTimeout: true}, ErrUnavailable},
		"the name server is failing": {&net.DNSError{IsTemporary: true}, ErrUnavailable},
	} {
		resolver := newResolver(&http.Client{Transport: failing{c.err}}, false)
		if _, err := resolver.Resolve(context.Background(), "nobody.example/acme/web:v1", nil); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
	ours := &Resolver{routes: map[string]RegistryRoute{"nobody.example": {}}}
	if err := ours.classify("nobody.example/acme/web:v1", nobody); !errors.Is(err, ErrUnavailable) {
		t.Errorf("the platform's own registry: %v, which is not the customer's to correct", err)
	}
}

// failing is a registry no request reaches.
type failing struct{ err error }

func (f failing) RoundTrip(*http.Request) (*http.Response, error) { return nil, f.err }
