package handler

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/edgefn"
)

// EXC-1318: a circle of calls ends when the runtime has no free worker. The customer must read that, in provisioning's
// own words: nothing the runtime wrote, no project, runtime name or address.

const circleWords = "call each other in a circle"

// What a function is answered when its own call was refused, as provisioning words it.
const circleAnswer = "the function runtime had no free worker. Functions that call each other in a circle end like this"

// What the runtime answers when no worker came free, with a name inside that must not travel on.
func refuseNoFreeWorker(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = io.WriteString(w, `{"error":"runtime busy: worker pool deno-pod-7 at 10.1.2.3 is full","code":"no_free_slot"}`)
}

func TestInvoke_NoFreeWorkerSaysThatACircleOfCallsEndsLikeThis(t *testing.T) {
	f, received := busyFixture(t, refuseNoFreeWorker)

	w := doJSON(f.router, http.MethodPost, testRestartBase+"/hello/invoke", map[string]any{})

	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "1" {
		t.Fatalf("answer = %d %q", w.Code, w.Header().Get("Retry-After"))
	}
	body := w.Body.String()
	if !strings.Contains(body, circleWords) {
		t.Errorf("body = %s", body)
	}
	for _, inner := range []string{"deno-pod-7", "10.1.2.3", testRestartProject, "__hello"} {
		if strings.Contains(body, inner) {
			t.Errorf("the answer names %q: %s", inner, body)
		}
	}
	if got := received.Load(); got != 1 {
		t.Errorf("the runtime received %d calls for 1 made", got)
	}
}

// Any other refusal keeps the words it had, also from a runtime that answers no body or no JSON.
func TestInvoke_AnyOtherBusyAnswerKeepsItsWords(t *testing.T) {
	for name, body := range map[string]string{
		"queue full":   `{"error":"runtime busy: too many requests waiting for a worker, try again"}`,
		"an older one": `{"error":"runtime busy: no free worker slot, try again"}`,
		"empty":        "",
		"not JSON":     "<html>no_free_slot</html>",
		"huge":         `{"error":"` + strings.Repeat("x", 1<<20) + `","code":"no_free_slot"}`,
	} {
		t.Run(name, func(t *testing.T) {
			f, _ := busyFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, body)
			})

			w := doJSON(f.router, http.MethodPost, testRestartBase+"/hello/invoke", map[string]any{})

			if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), msgRuntimeBusy) ||
				strings.Contains(w.Body.String(), circleWords) {
				t.Fatalf("answer = %d %.300s", w.Code, w.Body.String())
			}
		})
	}
}

// The task's last_error is the log of a cron call: the scheduler writes this error there as it is.
func TestScheduledCall_NoFreeWorkerWritesTheCircleWordsWithNoInnerName(t *testing.T) {
	f, _ := busyFixture(t, refuseNoFreeWorker)

	err := f.handler.SchedulerInvoker().Invoke(t.Context(), testRestartProject, "hello", "default", nil)

	assertCircleInTheLog(t, err)
}

// A circle a cron call starts is refused deeper down: the function hands on what it was answered, or throws it.
func TestScheduledCall_AFunctionThatHandsOnTheCircleAnswerLogsItsWords(t *testing.T) {
	for name, status := range map[string]string{"handed on": "503", "thrown": "500"} {
		t.Run(name, func(t *testing.T) {
			f, _ := busyFixture(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `{"status":`+status+`,"headers":{},"body":"{\"error\":\"`+circleAnswer+`\"}"}`)
			})

			err := f.handler.SchedulerInvoker().Invoke(t.Context(), testRestartProject, "hello", "default", nil)

			assertCircleInTheLog(t, err)
			if !strings.Contains(err.Error(), "function returned "+status) {
				t.Errorf("err = %v, want the function's status", err)
			}
		})
	}
}

// A function's own failure says its status alone, as before: its body is not copied into the log.
func TestScheduledCall_AFunctionsOwnFailureKeepsItsWords(t *testing.T) {
	f, _ := busyFixture(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"status":503,"headers":{},"body":"my upstream is down"}`)
	})

	err := f.handler.SchedulerInvoker().Invoke(t.Context(), testRestartProject, "hello", "default", nil)

	if err == nil || err.Error() != "invoke hello.default: function returned 503" {
		t.Fatalf("err = %v", err)
	}
}

func assertCircleInTheLog(t *testing.T, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), circleWords) {
		t.Fatalf("err = %v, want the words about a circle", err)
	}
	for _, inner := range []string{"deno-pod-7", "10.1.2.3", testRestartProject, "__hello", "http://"} {
		if strings.Contains(err.Error(), inner) {
			t.Errorf("the log names %q: %v", inner, err)
		}
	}
}

// Every route that runs a function says the same words.
func TestEveryInvokeRoute_NoFreeWorkerSaysTheCircleWords(t *testing.T) {
	f, _ := busyFixture(t, refuseNoFreeWorker)
	router := openInvokeRouter(t, f)

	for _, path := range invokeRoutePaths {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader("{}"))
		req.Header.Set(runtimeTokenHeader, edgefn.DeriveRuntimeSecret(f.handler.runtimeSecret, testRestartProject))
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), circleWords) {
			t.Errorf("%s = %d %s", path, w.Code, w.Body.String())
		}
	}
}
