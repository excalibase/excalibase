package middleware

import (
	"context"
	"net/http"
	"strings"
)

// EndStreamsOnShutdown ends a long-lived stream, an event stream or a switched
// protocol, when done closes. A shutdown waits for every request to finish, and
// a stream never does; ending it at the start of the drain frees its client to
// reconnect to another pod while ordinary requests still get the whole grace
// period. Pass the channel an http.Server's RegisterOnShutdown closes.
//
// A stream is known by its response, not its request: Streamable HTTP clients
// send Accept: text/event-stream on every POST, and a POST is a call in flight
// that keeps its grace period even when its answer streams. Only a GET whose
// response is text/event-stream, or 101 Switching Protocols, is ended. A nil
// done changes nothing.
func EndStreamsOnShutdown(done <-chan struct{}) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		if done == nil {
			return next
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				next.ServeHTTP(w, r)
				return
			}
			ctx, cancel := context.WithCancel(r.Context())
			defer cancel()
			watched := &streamWatch{ResponseWriter: w, requestEnded: ctx.Done(), cancel: cancel, done: done}
			next.ServeHTTP(watched, r.WithContext(ctx))
		})
	}
}

// streamWatch notices when its response turns out to be a stream and, from
// then on, ends the request when the shutdown signal arrives.
type streamWatch struct {
	http.ResponseWriter
	// requestEnded closes when the request's context ends, so the watcher goroutine leaves with it.
	requestEnded <-chan struct{}
	cancel       context.CancelFunc
	done         <-chan struct{}
	decided      bool
}

func (s *streamWatch) WriteHeader(status int) {
	s.decide(status)
	s.ResponseWriter.WriteHeader(status)
}

func (s *streamWatch) Write(body []byte) (int, error) {
	s.decide(http.StatusOK)
	return s.ResponseWriter.Write(body)
}

func (s *streamWatch) Flush() {
	s.decide(http.StatusOK)
	if flusher, ok := s.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// Unwrap lets http.ResponseController reach the real writer (Hijack, deadlines).
func (s *streamWatch) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *streamWatch) decide(status int) {
	if s.decided {
		return
	}
	s.decided = true
	if status != http.StatusSwitchingProtocols && !strings.HasPrefix(s.Header().Get("Content-Type"), "text/event-stream") {
		return
	}
	go func() {
		select {
		case <-s.done:
			s.cancel()
		case <-s.requestEnded:
		}
	}()
}
