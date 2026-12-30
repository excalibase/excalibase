package middleware

import (
	"bufio"
	"log"
	"net"
	"net/http"
	"slices"

	"github.com/excalibase/provisioning-poc/internal/dbconn"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/logsafe"
	"github.com/excalibase/provisioning-poc/internal/overbreak"
	"github.com/excalibase/provisioning-poc/internal/pgkeepalive"
)

// brokenRetryAfterSeconds is when to ask again after a database break.
const brokenRetryAfterSeconds = "5"

// The two answers over a break, in the shape of the other refusals. A read is
// asked to try again; anything else may have been saved before the break.
const (
	errBrokenRead  = `{"code":"unavailable","error":"` + domain.MsgNotJudged + `","status":503}` + "\n"
	errBrokenWrite = `{"code":"unavailable","error":"` + dbconn.Lost + `","status":503}` + "\n"
)

// rewrittenOnBreak are the answers a broken read or write was seen to turn into.
var rewrittenOnBreak = []int{http.StatusBadRequest, http.StatusNotFound, http.StatusInternalServerError, http.StatusServiceUnavailable}

// TryAgainWhenDatabaseBreaks answers an error given while a connection to the
// platform database broke as 503, whatever the handler made of it (EXC-1447):
// its status and its text then say nothing true about the request, and may
// carry our database's address. Only a GET or HEAD is told to try again. An
// answer marked with package overbreak keeps its own words.
// breaks counts the breaks.
func TryAgainWhenDatabaseBreaks(breaks func() uint64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(&breakWriter{ResponseWriter: w, request: r, breaks: breaks, before: breaks()}, r)
		})
	}
}

type breakWriter struct {
	http.ResponseWriter
	request           *http.Request
	breaks            func() uint64
	before            uint64
	started, replaced bool
	keep, nothingRan  bool
}

var _ overbreak.Marker = (*breakWriter)(nil)

func (w *breakWriter) Keep()       { w.keep = true }
func (w *breakWriter) NothingRan() { w.nothingRan = true }

func (w *breakWriter) WriteHeader(code int) {
	if w.started {
		return
	}
	// An informational status is not the answer.
	w.started = code >= http.StatusOK
	header := w.Header()
	// A read is told to try again as it is, so only a write has something of its own to keep there.
	kept := w.keep || (w.nothingRan && !w.reads() && code == http.StatusServiceUnavailable && header.Get(headerRetryAfter) != "")
	if !slices.Contains(rewrittenOnBreak, code) || w.breaks() == w.before {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.log(code, kept)
	if kept {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.replaced = true
	w.replace()
}

// log names the request and the cause. The path goes without its query, which
// can hold a signature or a token.
func (w *breakWriter) log(code int, kept bool) {
	outcome := "is answered 503"
	if kept {
		outcome = "keeps its own words"
	}
	log.Printf("ERROR: the platform database broke during a request; its %d %s: method=%s path=%s last_connection_error=%s",
		code, outcome, logsafe.Value(w.request.Method), logsafe.Value(w.request.URL.Path), logsafe.Value(pgkeepalive.LastBreak()))
}

func (w *breakWriter) replace() {
	header := w.Header()
	header.Del("Content-Length")
	header.Del("Content-Encoding")
	header.Del(headerRetryAfter)
	header.Set(headerContentType, jsonContentType)
	body := errBrokenWrite
	if w.reads() {
		header.Set(headerRetryAfter, brokenRetryAfterSeconds)
		body = errBrokenRead
	}
	w.ResponseWriter.WriteHeader(http.StatusServiceUnavailable)
	// A caller that is gone gets nothing either way.
	_, _ = w.ResponseWriter.Write([]byte(body))
}

func (w *breakWriter) reads() bool {
	return w.request.Method == http.MethodGet || w.request.Method == http.MethodHead
}

func (w *breakWriter) Write(b []byte) (int, error) {
	w.started = true
	if w.replaced {
		return len(b), nil
	}
	return w.ResponseWriter.Write(b)
}

// Flush keeps streams flushing; Unwrap gives http.ResponseController the rest.
func (w *breakWriter) Flush() {
	w.started = true
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *breakWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *breakWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(w.ResponseWriter).Hijack()
}
