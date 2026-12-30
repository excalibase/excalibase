package middleware

import (
	"bufio"
	"log"
	"net"
	"net/http"
	"slices"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// brokenRetryAfterSeconds is when to ask again after a database break.
const brokenRetryAfterSeconds = "5"

// errBrokenDatabase carries domain.MsgNotJudged in the shape of the other refusals.
const errBrokenDatabase = `{"code":"unavailable","error":"` + domain.MsgNotJudged + `","status":503}` + "\n"

// rewrittenOnBreak are the answers a broken read or write was seen to turn into.
var rewrittenOnBreak = []int{http.StatusBadRequest, http.StatusNotFound, http.StatusInternalServerError, http.StatusServiceUnavailable}

// TryAgainWhenDatabaseBreaks answers an error given while a connection to the
// platform database broke as 503 "try again", whatever the handler made of it
// (EXC-1447): its status and its text then say nothing true about the request,
// and may carry our database's address. breaks counts the breaks.
func TryAgainWhenDatabaseBreaks(breaks func() uint64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(&breakWriter{ResponseWriter: w, breaks: breaks, before: breaks()}, r)
		})
	}
}

type breakWriter struct {
	http.ResponseWriter
	breaks            func() uint64
	before            uint64
	started, replaced bool
}

func (w *breakWriter) WriteHeader(code int) {
	if w.started {
		return
	}
	// An informational status is not the answer.
	w.started = code >= http.StatusOK
	if !slices.Contains(rewrittenOnBreak, code) || w.breaks() == w.before {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.replaced = true
	log.Printf("ERROR: the platform database broke during a request; its %d is answered 503", code)
	header := w.Header()
	header.Del("Content-Length")
	header.Del("Content-Encoding")
	header.Set(headerContentType, jsonContentType)
	header.Set(headerRetryAfter, brokenRetryAfterSeconds)
	w.ResponseWriter.WriteHeader(http.StatusServiceUnavailable)
	// A caller that is gone gets nothing either way.
	_, _ = w.ResponseWriter.Write([]byte(errBrokenDatabase))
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
