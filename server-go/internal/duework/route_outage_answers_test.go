package duework

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/excalibase/provisioning-poc/internal/ours"
)

// The real uploader: one part of a dump meets the outage, the other parts go through.
func TestOnePartOfAMultipartUploadIsLost(t *testing.T) {
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		q := r.URL.Query()
		switch {
		case r.Method == http.MethodPost && q.Has("uploads"):
			_, _ = io.WriteString(w, `<InitiateMultipartUploadResult><Bucket>b</Bucket><Key>k</Key><UploadId>u</UploadId></InitiateMultipartUploadResult>`)
		case r.Method == http.MethodPut && q.Get("partNumber") == "1":
			w.WriteHeader(503)
		case r.Method == http.MethodPut:
			mu.Unlock()
			_, _ = io.Copy(io.Discard, r.Body)
			time.Sleep(4 * time.Second) // its answer comes after the last no of part 1
			mu.Lock()
			w.Header().Set("ETag", `"x"`)
		default:
			w.WriteHeader(204)
		}
	}))
	defer srv.Close()
	client := s3.New(s3.Options{Region: "auto", BaseEndpoint: aws.String(srv.URL), UsePathStyle: true, Credentials: credentials.NewStaticCredentialsProvider("a", "b", ""),
		HTTPClient: &http.Client{Transport: ours.Transport("the object storage", http.DefaultTransport)}})
	// With the uploader's own cancel of the other parts out of the way the order of the answers decides.
	for _, parts := range []int{1, 5} {
		f := three(t, Step{Name: "a", Limit: 60 * time.Second, Still: 60 * time.Second, Do: func(ctx context.Context, _ *routeJob) error {
			up := manager.NewUploader(client, func(u *manager.Uploader) { u.PartSize = 5 << 20; u.Concurrency = parts })
			_, err := up.Upload(ctx, &s3.PutObjectInput{Bucket: aws.String("b"), Key: aws.String("k"), Body: bytes.NewReader(make([]byte, 11<<20))})
			return err
		}})
		t.Logf("concurrency %d: failures %d undoing %v note %q", parts, f.job.Failures, f.job.Undoing, f.note)
		wantUncounted(t, f)
	}
}

// Same path, another question (a list with another label, another part): its answer hides the outage.
func TestAnotherQuestionToTheSamePathExcusesNothing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("labelSelector") == "a" {
			w.WriteHeader(503)
		}
	}))
	defer srv.Close()
	wantUncounted(t, three(t, Step{Name: "a", Do: func(ctx context.Context, _ *routeJob) error {
		return errors.Join(get(ctx, watched(), srv.URL+"/pods?labelSelector=a"), get(ctx, watched(), srv.URL+"/pods?labelSelector=b"))
	}}))
}

// The answer begins and then nothing more comes, until the step's time is up or its own short limit.
func TestSilentInTheMiddleOfTheAnswerIsNeverCounted(t *testing.T) {
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte("half"))
		w.(http.Flusher).Flush()
		<-done
	}))
	defer srv.Close()
	defer close(done)
	t.Run("step", func(t *testing.T) {
		wantUncounted(t, three(t, Step{Name: "a", Limit: 6 * time.Second, Do: func(ctx context.Context, _ *routeJob) error { return get(ctx, watched(), srv.URL) }}))
	})
	t.Run("own limit", func(t *testing.T) {
		wantUncounted(t, three(t, Step{Name: "a", Do: func(ctx context.Context, _ *routeJob) error {
			ctx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
			defer cancel()
			return get(ctx, watched(), srv.URL)
		}}))
	})
}

// The service takes the connection and part of the file, then is silent.
func TestSilentInTheMiddleOfAnUploadIsNeverCounted(t *testing.T) {
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { <-done }))
	defer srv.Close()
	defer close(done)
	wantUncounted(t, three(t, Step{Name: "a", Limit: 6 * time.Second, Do: func(ctx context.Context, _ *routeJob) error {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPut, srv.URL, strings.NewReader(strings.Repeat("x", 50<<20)))
		_, err := watched().Do(req)
		return err
	}}))
}

func many(t *testing.T, step Step, n int) *fakeRoutes {
	route := Route{Name: "restore", Tries: 3, Steps: []Step{step}}
	f := newJob(route)
	r := oneRoute(f, route)
	r.Ours = []func(context.Context) error{func(context.Context) error { return nil }}
	for range n {
		if f.job.Undoing {
			break
		}
		_ = goOn(t, r, f)
	}
	return f
}

// Reverse: this one object always gets a 500, while every question of the runner is answered "all well".
func TestANoOfFiveHundredForThisJobOnlyHasAnEnd(t *testing.T) {
	srv := httptest.NewServer(answers(500))
	defer srv.Close()
	wantTurned(t, many(t, Step{Name: "a", Do: func(ctx context.Context, _ *routeJob) error { return get(ctx, watched(), srv.URL) }}, 1000))
}

// Reverse: a side question nobody needs is always 503; the step fails by itself on a broken backup.
func TestASideQuestionThatIsAlwaysLostHasAnEnd(t *testing.T) {
	srv := httptest.NewServer(answers(503))
	defer srv.Close()
	wantTurned(t, many(t, Step{Name: "a", Do: func(ctx context.Context, _ *routeJob) error {
		_ = get(ctx, watched(), srv.URL+"/side")
		return errors.New("the backup is broken")
	}}, 1000))
}

// Honest: the customer's pod stops giving the dump while the storage waits for it. Counted.
func TestASourceThatStopsIsCounted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { _, _ = io.Copy(io.Discard, r.Body) }))
	defer srv.Close()
	wantTurned(t, three(t, Step{Name: "a", Limit: 6 * time.Second, Do: func(ctx context.Context, _ *routeJob) error {
		body, feed := io.Pipe()
		defer body.Close()
		go func() { _, _ = feed.Write([]byte("begin")) }()
		req, _ := http.NewRequestWithContext(ctx, http.MethodPut, srv.URL, body)
		_, err := watched().Do(req)
		return err
	}}))
}

// Honest: the step is slow with what it has read, and its time ends. Counted.
func TestASlowReaderIsCounted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(make([]byte, 1<<20)) }))
	defer srv.Close()
	wantTurned(t, three(t, Step{Name: "a", Limit: 6 * time.Second, Do: func(ctx context.Context, _ *routeJob) error {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL, nil)
		resp, err := watched().Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		_, _ = resp.Body.Read(make([]byte, 10))
		<-ctx.Done()
		return ctx.Err()
	}}))
}

// A step that does not listen hangs in a silent service and is left behind: still ours.
func TestAStepLeftBehindInASilentServiceIsNeverCounted(t *testing.T) {
	url := silent(t)
	wantUncounted(t, three(t, Step{Name: "a", Limit: 6 * time.Second, Do: func(ctx context.Context, _ *routeJob) error {
		return get(context.WithoutCancel(ctx), watched(), url)
	}}))
}

// The same request twice at once: the answer to one does not excuse the other.
func TestTheSameQuestionTwiceAtOnceAndOnlyOneIsAnswered(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if n.Add(1)%2 == 1 {
			time.Sleep(100 * time.Millisecond)
			w.WriteHeader(503)
			return
		}
		time.Sleep(200 * time.Millisecond)
	}))
	defer srv.Close()
	wantUncounted(t, three(t, Step{Name: "a", Do: func(ctx context.Context, _ *routeJob) error {
		first := make(chan error)
		go func() { first <- get(ctx, watched(), srv.URL) }()
		time.Sleep(20 * time.Millisecond)
		second := get(ctx, watched(), srv.URL)
		return errors.Join(<-first, second)
	}}))
}

// Two alike at once, the second refused; the step asks once more and is answered. What fails after that is the job's.
func TestAskedTwiceAtOnceAndThenAnsweredExcusesNothing(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch n.Add(1) % 3 {
		case 1:
			time.Sleep(100 * time.Millisecond)
		case 2:
			w.WriteHeader(503)
		}
	}))
	defer srv.Close()
	wantTurned(t, three(t, Step{Name: "a", Do: func(ctx context.Context, _ *routeJob) error {
		first := make(chan error)
		go func() { first <- get(ctx, watched(), srv.URL) }()
		time.Sleep(20 * time.Millisecond)
		_ = get(ctx, watched(), srv.URL) // refused for now
		<-first
		_ = get(ctx, watched(), srv.URL) // answered
		return errors.New("the backup is broken")
	}}))
}

// An outage just when the looks are spent, of our database or of a service, does not give all of them again.
func TestAnOutageAtTheLastLookGivesNoNewOnes(t *testing.T) {
	srv := httptest.NewServer(answers(500))
	defer srv.Close()
	for _, who := range []string{"our database", "a service"} {
		route := Route{Name: "restore", Tries: 3, Steps: []Step{{Name: "a", Do: func(ctx context.Context, _ *routeJob) error { return get(ctx, watched(), srv.URL) }}}}
		f := newJob(route)
		f.job.Looks = maxLooks
		r := oneRoute(f, route)
		asked := 0
		r.Ours = []func(context.Context) error{func(context.Context) error {
			if asked++; who == "a service" && asked == 2 { // well when asked first, away a moment later
				return errors.New("away")
			}
			return nil
		}}
		if who == "our database" {
			f.askErr = errors.New("away")
		}
		_ = goOn(t, r, f)
		if f.job.Undoing || f.job.Failures != 0 {
			t.Errorf("%s: the outage itself was counted", who)
		}
		f.askErr = nil
		_ = goOn(t, r, f)
		if !f.job.Undoing {
			t.Errorf("%s: the looks began again: %d", who, f.job.Looks)
		}
	}
}
