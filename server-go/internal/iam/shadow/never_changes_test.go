package shadow

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

// behaviours are the shapes of answer a handler gives; each must come out
// identical with the shadow check on and over a platform store that misbehaves.
var behaviours = map[string]http.HandlerFunc{
	"a plain answer": func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Add("Set-Cookie", "a=1")
		w.Header().Add("Set-Cookie", "b=2")
		_, _ = io.WriteString(w, `{"ok":true}`)
	},
	"a refusal": func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"error":"insufficient permissions"}`, http.StatusForbidden)
	},
	"a handler error": func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "boom")
	},
	"a redirect": func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/elsewhere", http.StatusFound) },
	"no body":    func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) },
	"a large body": func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("x", 1<<20))
	},
	"a handler panic": func(http.ResponseWriter, *http.Request) { panic("handler failure") },
}

// stores are the ways the platform store can fail the check: each is a thing
// that must never reach the request.
func stores(t *testing.T) map[string]func(*directory) {
	t.Helper()
	return map[string]func(*directory){
		"a healthy store":      func(*directory) {},
		"a store that is down": func(d *directory) { d.err = errDown },
		"a store that panics":  func(d *directory) { d.boom = true },
		"a store that never answers": func(d *directory) {
			d.hold = make(chan struct{})
			t.Cleanup(func() { close(d.hold) })
		},
	}
}

func TestShadowNeverChangesAnAnswer(t *testing.T) {
	for behaviour, handler := range behaviours {
		want := answerOf(served(nil, aMember(), handler))
		for storeName, break_ := range stores(t) {
			t.Run(behaviour+" over "+storeName, func(t *testing.T) {
				dir, got := &directory{}, &recorded{}
				break_(dir)
				shadow := shadowOver(true, dir, got, func(o *Options) { o.Timeout = 100 * time.Millisecond })
				defer shadow.Close()
				have := answerOf(served(shadow, aMember(), handler))
				if have.status != want.status || have.body != want.body || !reflect.DeepEqual(have.header, want.header) {
					t.Fatalf("the answer changed:\n with shadow %+v\n without     %+v", have, want)
				}
			})
		}
	}
}

func TestShadowAddsNoLatencyWhileTheStoreIsSlow(t *testing.T) {
	dir, got := &directory{hold: make(chan struct{})}, &recorded{}
	shadow := shadowOver(true, dir, got, func(o *Options) { o.Timeout = 10 * time.Second })
	handler := served(shadow, aMember(), behaviours["a plain answer"])
	started := time.Now()
	for i := 0; i < 20; i++ {
		answerOf(handler)
	}
	elapsed := time.Since(started)
	close(dir.hold)
	shadow.Idle()
	shadow.Close()
	if elapsed > time.Second {
		t.Fatalf("20 requests took %v while the platform store held every check", elapsed)
	}
}

func TestShadowDropsAndCountsWhenThePoolIsFull(t *testing.T) {
	dir, got := &directory{hold: make(chan struct{})}, &recorded{}
	shadow := shadowOver(true, dir, got, func(o *Options) {
		o.Workers, o.QueueSize, o.Timeout = 1, 2, 10*time.Second
	})
	before := runtime.NumGoroutine()
	handler := served(shadow, aMember(), behaviours["a plain answer"])
	for i := 0; i < 100; i++ {
		answerOf(handler)
	}
	// One worker is bounded; an unbounded pool would leave about 100. The slack
	// absorbs goroutines the test runtime starts and stops meanwhile.
	if grown := runtime.NumGoroutine() - before; grown > 10 {
		t.Errorf("%d goroutines were left behind by 100 requests; the pool is not bounded", grown)
	}
	dropped := got.ofKind(KindDropped)
	close(dir.hold)
	shadow.Idle()
	shadow.Close()
	if dropped < 90 {
		t.Fatalf("dropped %d of 100 with a pool of 1 worker and 2 places; the rest must be counted as dropped", dropped)
	}
}

func TestShadowPanicsAreContainedAndCounted(t *testing.T) {
	dir, got := &directory{boom: true}, &recorded{}
	shadow := shadowOver(true, dir, got, nil)
	defer shadow.Close()
	handler := served(shadow, aMember(), behaviours["a plain answer"])
	for i := 0; i < 3; i++ {
		if have := answerOf(handler); have.status != http.StatusOK {
			t.Fatalf("status %d", have.status)
		}
	}
	shadow.Idle()
	if got.ofKind(KindPanic) != 3 {
		t.Fatalf("panics counted %d, want 3", got.ofKind(KindPanic))
	}
}

func TestShadowOffDoesNothing(t *testing.T) {
	dir, got := &directory{}, &recorded{}
	shadow := shadowOver(false, dir, got, nil)
	want := answerOf(served(nil, aMember(), behaviours["a plain answer"]))
	have := answerOf(served(shadow, aMember(), behaviours["a plain answer"]))
	shadow.Idle()
	if !reflect.DeepEqual(have, want) {
		t.Fatalf("the answer changed with the flag off: %+v vs %+v", have, want)
	}
	if dir.callCount() != 0 || len(got.all()) != 0 || shadow.started.Load() {
		t.Fatalf("flag off still did work: %d store calls, %d results, started=%v", dir.callCount(), len(got.all()), shadow.started.Load())
	}
}

// A stream must reach the client as the handler writes it: the shadow check
// wraps the writer, and the wrapper must pass flushing through.
func TestShadowKeepsAStreamStreaming(t *testing.T) {
	release := make(chan struct{})
	stream := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("the writer lost its Flusher")
			return
		}
		_, _ = io.WriteString(w, "data: first\n\n")
		flusher.Flush()
		<-release
		_, _ = io.WriteString(w, "data: second\n\n")
	}
	dir, got := &directory{}, &recorded{}
	shadow := shadowOver(true, dir, got, nil)
	defer shadow.Close()
	server := httptest.NewServer(served(shadow, aMember(), stream))
	defer server.Close()
	response, err := http.Get(server.URL + aRoute)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	line, err := bufio.NewReader(response.Body).ReadString('\n')
	if err != nil || line != "data: first\n" {
		t.Fatalf("the first event did not arrive while the handler was still running: %q, %v", line, err)
	}
	close(release)
}

// A websocket upgrade takes the connection: the wrapper must hand it over.
func TestShadowKeepsAnUpgradedConnectionHijackable(t *testing.T) {
	upgrade := func(w http.ResponseWriter, _ *http.Request) {
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			t.Error("the writer lost its Hijacker")
			return
		}
		conn, buffered, err := hijacker.Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		defer conn.Close()
		_, _ = buffered.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: test\r\n\r\nhello")
		_ = buffered.Flush()
	}
	dir, got := &directory{}, &recorded{}
	shadow := shadowOver(true, dir, got, nil)
	defer shadow.Close()
	server := httptest.NewServer(served(shadow, aMember(), upgrade))
	defer server.Close()
	conn, err := net.Dial("tcp", server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_, _ = io.WriteString(conn, "GET "+aRoute+" HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: test\r\n\r\n")
	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	everything, _ := io.ReadAll(conn)
	if !strings.Contains(string(everything), "101 Switching Protocols") || !strings.HasSuffix(string(everything), "hello") {
		t.Fatalf("the upgraded connection was not handed over: %q", everything)
	}
	eventually(t, "the hijacked request to be compared", func() bool { return got.ofKind(KindCompared) == 1 })
}

// The credential is read from the context the auth middleware set. A client
// that sends headers naming someone else, with no credential resolved, is anonymous.
func TestShadowReadsTheCredentialFromTheContextNotTheRequest(t *testing.T) {
	dir, got := &directory{}, &recorded{}
	shadow := shadowOver(true, dir, got, nil)
	defer shadow.Close()
	router := served(shadow, nil, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", http.StatusUnauthorized) })
	request := httptest.NewRequest(http.MethodGet, aRoute, nil)
	request.Header.Set("X-User-Id", "usr-admin")
	request.Header.Set("X-Org-Id", "org-a")
	request.Header.Set("Authorization", "Bearer a-forged-token")
	router.ServeHTTP(httptest.NewRecorder(), request)
	shadow.Idle()
	results := got.all()
	if len(results) != 1 || results[0].Direction != DirectionBothRefuse || results[0].Reason != "not-authenticated" {
		t.Fatalf("a caller the middleware did not authenticate was judged as someone: %+v", results)
	}
}
