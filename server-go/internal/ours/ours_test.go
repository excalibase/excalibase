package ours

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var client = &http.Client{Transport: Transport("the cluster", http.DefaultTransport)}

// server answers with the status in ?status=, breaks off on /cut and /half, and keeps silent on /silent and /stalls.
func server(t *testing.T) string {
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		switch r.URL.Path {
		case "/silent":
			<-done
		case "/half", "/stalls":
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte("half"))
			w.(http.Flusher).Flush()
			if r.URL.Path == "/stalls" {
				<-done
			}
			panic(http.ErrAbortHandler)
		case "/cut":
			panic(http.ErrAbortHandler)
		}
		switch r.URL.Query().Get("status") {
		case "403":
			w.WriteHeader(403)
		case "408":
			w.WriteHeader(408)
		case "429":
			w.WriteHeader(429)
		case "503":
			w.WriteHeader(503)
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(done) })
	return srv.URL
}

// ask sends one request as a step does and reads the answer to its end.
func ask(ctx context.Context, url, body string) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	resp, err := client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	_, _ = io.ReadAll(resp.Body)
}

func TestWhatCountsAsNoAnswer(t *testing.T) {
	url := server(t)
	for path, lost := range map[string]bool{
		"/": false, "/?status=403": false, "/?status=408": true, "/?status=429": true, "/?status=503": true,
		"/cut": true, "/half": true,
	} {
		for _, body := range []string{"", "x"} {
			ctx, record := Watch(context.Background())
			ask(ctx, url+path, body)
			if got := record.Lost() != ""; got != lost {
				t.Errorf("%s with body %q: lost %v, want %v", path, body, got, lost)
			}
		}
	}
}

func TestTheStepsOwnLimitForARequest(t *testing.T) {
	url := server(t)
	for _, path := range []string{"/silent", "/stalls"} {
		step, record := Watch(context.Background())
		ctx, cancel := context.WithTimeout(step, 100*time.Millisecond)
		ask(ctx, url+path, "")
		cancel()
		if record.Lost() != "the cluster" {
			t.Errorf("%s: a service that stayed silent is not named", path)
		}
	}
}

func TestARequestThatWasOnlyCalledOffIsNotLost(t *testing.T) {
	url := server(t)
	step, record := Watch(context.Background())
	ctx, cancel := context.WithCancel(step)
	time.AfterFunc(100*time.Millisecond, cancel)
	ask(ctx, url+"/silent", "")
	if what := record.Lost(); what != "" {
		t.Errorf("lost %q", what)
	}
}

func TestWithoutARecordTheRequestJustGoes(t *testing.T) {
	ask(context.Background(), server(t)+"/?status=503", "x")
	Cut(context.Background(), "a command in the pod")
}

func TestACommandThatBrokeOffIsNamed(t *testing.T) {
	ctx, record := Watch(context.Background())
	if record.Broken() != "" {
		t.Error("nothing broke off yet")
	}
	Cut(ctx, "a command in the pod")
	if record.Broken() != "a command in the pod" {
		t.Errorf("broken %q", record.Broken())
	}
}
