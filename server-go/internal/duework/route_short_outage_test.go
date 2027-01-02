package duework

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/excalibase/provisioning-poc/internal/ours"
)

func breaks(w http.ResponseWriter) {
	conn, _, _ := w.(http.Hijacker).Hijack()
	_ = conn.Close()
}

func answers(status int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }
}

// get is a step's call; its error is flattened, as a builder who forgot everything would hand it on.
func get(ctx context.Context, client *http.Client, url string) error {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	resp, err := client.Do(req)
	if err != nil {
		return errors.New("could not ask: " + err.Error())
	}
	defer resp.Body.Close()
	if _, err := io.ReadAll(resp.Body); err != nil {
		return errors.New("could not read: " + err.Error())
	}
	if resp.StatusCode >= 300 {
		return fmt.Errorf("it said %d", resp.StatusCode)
	}
	return nil
}

func watched() *http.Client {
	return &http.Client{Transport: ours.Transport("the cluster", &http.Transport{DisableKeepAlives: true})}
}

// three runs the step as three claims would. The service is back each time before the runner asks.
func three(t *testing.T, step Step) *fakeRoutes {
	t.Helper()
	route := Route{Name: "restore", Tries: 3, Steps: []Step{step}}
	f := newJob(route)
	r := oneRoute(f, route)
	r.Ours = []func(context.Context) error{func(context.Context) error { return nil }}
	for range 3 {
		if f.job.Undoing {
			break
		}
		_ = goOn(t, r, f)
	}
	return f
}

func wantUncounted(t *testing.T, f *fakeRoutes) {
	t.Helper()
	if f.job.Failures != 0 || f.job.Undoing || f.over {
		t.Errorf("our outage counted: failures %d, turned round %v, over %v, note %q", f.job.Failures, f.job.Undoing, f.over, f.note)
	}
}

func wantTurned(t *testing.T, f *fakeRoutes) {
	t.Helper()
	if !f.job.Undoing {
		t.Errorf("a real failure was not counted: failures %d, looks %d, note %q", f.job.Failures, f.job.Looks, f.note)
	}
}

// An outage that is over when the runner asks is still ours, whatever the step says of it.
func TestAShortOutageIsNeverCounted(t *testing.T) {
	gone, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_ = gone.Close()
	for name, handler := range map[string]http.HandlerFunc{
		"refused": nil, "cut before the answer": func(w http.ResponseWriter, _ *http.Request) { breaks(w) },
		"cut in the answer": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte("half"))
			w.(http.Flusher).Flush()
			breaks(w)
		},
		"500": answers(500), "502": answers(502), "503": answers(503), "504": answers(504), "429": answers(429),
	} {
		t.Run(name, func(t *testing.T) {
			url := "http://" + gone.Addr().String()
			if handler != nil {
				srv := httptest.NewServer(handler)
				defer srv.Close()
				url = srv.URL
			}
			wantUncounted(t, three(t, Step{Name: "a", Do: func(ctx context.Context, _ *routeJob) error { return get(ctx, watched(), url) }}))
		})
	}
}

// silent never answers; its connections end with the test.
func silent(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return "http://" + l.Addr().String()
}

func TestASilentServiceIsNeverCounted(t *testing.T) {
	t.Parallel()
	url := silent(t)
	t.Run("until the step's time is up", func(t *testing.T) {
		t.Parallel()
		f := three(t, Step{Name: "a", Limit: 6 * time.Second, Do: func(ctx context.Context, _ *routeJob) error { return get(ctx, watched(), url) }})
		wantUncounted(t, f)
		if !f.job.Hung {
			t.Error("a job that hangs takes an ordinary place")
		}
	})
	t.Run("until the time the step gave it", func(t *testing.T) {
		t.Parallel()
		wantUncounted(t, three(t, Step{Name: "a", Do: func(ctx context.Context, _ *routeJob) error {
			ctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
			defer cancel()
			return get(ctx, watched(), url)
		}}))
	})
}

func TestARealNoIsStillCounted(t *testing.T) {
	for _, status := range []int{400, 401, 403, 404, 409, 422} {
		srv := httptest.NewServer(answers(status))
		wantTurned(t, three(t, Step{Name: "a", Do: func(ctx context.Context, _ *routeJob) error { return get(ctx, watched(), srv.URL) }}))
		srv.Close()
	}
}

// A customer's own database that does not answer is the job's failure: hidden, its restore would never end.
func TestACustomersDatabaseThatIsAwayIsStillCounted(t *testing.T) {
	url := silent(t)
	wantTurned(t, three(t, Step{Name: "a", Do: func(ctx context.Context, _ *routeJob) error {
		db, err := sql.Open("postgres", "postgres://x@"+strings.TrimPrefix(url, "http://")+"/x?sslmode=disable&connect_timeout=1")
		if err != nil {
			return err
		}
		defer db.Close()
		return db.PingContext(ctx)
	}}))
}

// A step that asks the cluster again and again until its time is up hangs by itself: the last question was only called off.
func TestAStepThatAsksUntilItsTimeIsUpIsCounted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(50 * time.Millisecond):
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	wantTurned(t, three(t, Step{Name: "a", Limit: 320 * time.Millisecond, Do: func(ctx context.Context, _ *routeJob) error {
		for {
			if err := get(ctx, watched(), srv.URL); err != nil {
				return err
			}
		}
	}}))
}

// A big file that is still on its way when the time is up is a slow copy, not a silent service.
func TestASlowUploadIsCounted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { _, _ = io.Copy(io.Discard, r.Body) }))
	defer srv.Close()
	wantTurned(t, three(t, Step{Name: "a", Limit: 6 * time.Second, Do: func(ctx context.Context, _ *routeJob) error {
		body, feed := io.Pipe()
		go func() {
			for {
				if _, err := feed.Write(make([]byte, 1000)); err != nil {
					return
				}
				time.Sleep(100 * time.Millisecond)
			}
		}()
		defer body.Close()
		req, _ := http.NewRequestWithContext(ctx, http.MethodPut, srv.URL, body)
		_, err := watched().Do(req)
		return err
	}}))
}

// The same request answered at the second go excuses the first: what fails after it is the job's.
func TestAnOutageTheStepGotOverExcusesNothing(t *testing.T) {
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if asked.Add(1)%2 == 1 {
			w.WriteHeader(503)
		}
	}))
	defer srv.Close()
	wantTurned(t, three(t, Step{Name: "a", Do: func(ctx context.Context, _ *routeJob) error {
		_ = get(ctx, watched(), srv.URL) // refused for now
		_ = get(ctx, watched(), srv.URL) // answered
		return errors.New("the backup is broken")
	}}))
}

func TestTwoQuestionsAtOnceAndOnlyOneIsAnswered(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/lost" {
			w.WriteHeader(503)
			return
		}
		time.Sleep(50 * time.Millisecond)
	}))
	defer srv.Close()
	wantUncounted(t, three(t, Step{Name: "a", Do: func(ctx context.Context, _ *routeJob) error {
		var all sync.WaitGroup
		errs := make([]error, 2)
		for i, path := range []string{"/lost", "/fine"} {
			all.Go(func() { errs[i] = get(ctx, watched(), srv.URL+path) })
		}
		all.Wait()
		return errors.Join(errs...)
	}}))
}

// One customer's step meets the outage, another's fails by itself at the same moment: only the first is excused.
func TestAnOutageExcusesOnlyWhoMetIt(t *testing.T) {
	srv := httptest.NewServer(answers(503))
	defer srv.Close()
	both := make(chan struct{})
	var met, other *fakeRoutes
	var all sync.WaitGroup
	all.Go(func() {
		met = three(t, Step{Name: "a", Do: func(ctx context.Context, _ *routeJob) error {
			err := get(ctx, watched(), srv.URL)
			both <- struct{}{}
			return err
		}})
	})
	all.Go(func() {
		other = three(t, Step{Name: "a", Do: func(context.Context, *routeJob) error { <-both; return errors.New("the backup is broken") }})
	})
	all.Wait()
	wantUncounted(t, met)
	wantTurned(t, other)
}

func TestRefusedIsRefusedAlsoInAnOutage(t *testing.T) {
	srv := httptest.NewServer(answers(503))
	defer srv.Close()
	f := three(t, Step{Name: "a", Do: func(ctx context.Context, _ *routeJob) error {
		return fmt.Errorf("%w: %w", ErrRefused, get(ctx, watched(), srv.URL))
	}})
	wantTurned(t, f)
}

// A step that only says "not ready yet" when the cluster is silent is not at its end for that.
func TestAShortOutageIsNotTheEndOfTheLooks(t *testing.T) {
	srv := httptest.NewServer(answers(503))
	defer srv.Close()
	f := three(t, Step{Name: "a", Looks: 2, Do: func(ctx context.Context, _ *routeJob) error {
		if err := get(ctx, watched(), srv.URL); err != nil {
			return Later(time.Second, "not ready")
		}
		return nil
	}})
	wantUncounted(t, f)
}

func TestAShortOutageWhileTakingBack(t *testing.T) {
	srv := httptest.NewServer(answers(503))
	defer srv.Close()
	route := Route{Name: "create", Tries: 3, Steps: []Step{{Name: "a", Undo: func(ctx context.Context, _ *routeJob) error { return get(ctx, watched(), srv.URL) }}}}
	f := newJob(route)
	f.job.Undoing, f.job.Done = true, []string{"a"}
	r := oneRoute(f, route)
	for range 3 {
		_ = goOn(t, r, f)
	}
	if f.job.Failures != 0 || f.over {
		t.Errorf("failures %d, over %v", f.job.Failures, f.over)
	}
}

// Nobody can tell whether the cluster or the customer's pod cut a command off: no failure, but it has an end.
func TestACommandThatBreaksOffIsNoFailureAndHasAnEnd(t *testing.T) {
	step := Step{Name: "a", Looks: 5, Do: func(ctx context.Context, _ *routeJob) error {
		ours.Cut(ctx, "a command in the pod")
		return errors.New("exec: unexpected EOF")
	}}
	wantUncounted(t, three(t, step))
	step.Looks = 1
	wantTurned(t, three(t, step))
}

// The real clients, with their own tries, through the same transport.
func TestTheRealClientsSayItThemselves(t *testing.T) {
	kube := func(url string) func(context.Context) error {
		client, err := kubernetes.NewForConfig(&rest.Config{Host: url, WrapTransport: func(next http.RoundTripper) http.RoundTripper { return ours.Transport("the cluster", next) }})
		if err != nil {
			t.Fatal(err)
		}
		return func(ctx context.Context) error {
			_, err := client.CoreV1().Pods("n").Get(ctx, "p", metav1.GetOptions{})
			return err
		}
	}
	store := func(url string) func(context.Context) error {
		client := s3.New(s3.Options{Region: "auto", BaseEndpoint: aws.String(url), UsePathStyle: true, Credentials: credentials.NewStaticCredentialsProvider("a", "b", ""),
			HTTPClient: &http.Client{Transport: ours.Transport("the object storage", http.DefaultTransport)}})
		return func(ctx context.Context) error {
			_, err := client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("b"), Key: aws.String("k")})
			return err
		}
	}
	for name, client := range map[string]func(string) func(context.Context) error{"cluster": kube, "storage": store} {
		for how, handler := range map[string]http.HandlerFunc{"cut": func(w http.ResponseWriter, _ *http.Request) { breaks(w) }, "503": answers(503), "403": answers(403)} {
			t.Run(name+" "+how, func(t *testing.T) {
				srv := httptest.NewServer(handler)
				defer srv.Close()
				ask := client(srv.URL)
				f := three(t, Step{Name: "a", Do: func(ctx context.Context, _ *routeJob) error {
					if err := ask(ctx); err != nil {
						return errors.New(err.Error())
					}
					return nil
				}})
				if how == "403" {
					wantTurned(t, f)
				} else {
					wantUncounted(t, f)
				}
			})
		}
	}
}
