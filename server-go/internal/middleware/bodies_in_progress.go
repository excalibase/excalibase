package middleware

import (
	"encoding/json"
	"math"
	"net/http"
	"strconv"
	"sync"

	"github.com/excalibase/provisioning-poc/internal/overbreak"
)

// inProgress counts what the requests with a body hold open, per address and in
// all. A request weighs one, or the bytes it may make the server hold.
type inProgress struct {
	mu   sync.Mutex
	open map[string]int
	all  int
}

func (p *inProgress) enter(address string, weight, perAddress, inAll int) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.open[address]+weight > perAddress || p.all+weight > inAll {
		return false
	}
	p.open[address] += weight
	p.all += weight
	return true
}

func (p *inProgress) leave(address string, weight int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.all -= weight
	if p.open[address] -= weight; p.open[address] <= 0 {
		delete(p.open, address)
	}
}

const busyRetrySeconds = 2

// LimitBodiesInProgress lets one address have at most limit requests with a body
// in progress. It answers the next one 503 before reading any of it, so what an
// address can make the server hold is bounded however slowly it sends (EXC-1419).
func LimitBodiesInProgress(limit int, address func(*http.Request) string) func(http.Handler) http.Handler {
	counted := &inProgress{open: map[string]int{}}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.ContentLength == 0 {
				next.ServeHTTP(w, r)
				return
			}
			from := address(r)
			if !counted.enter(from, 1, limit, math.MaxInt) {
				refuseBusy(w)
				return
			}
			defer counted.leave(from, 1)
			next.ServeHTTP(w, r)
		})
	}
}

// refuseBusy answers 503 and drops the connection. Left to the server it would
// stay a while with the unread body in memory.
func refuseBusy(w http.ResponseWriter) {
	writeAndDrop(w, busyBody())
}

func busyBody() []byte {
	body, _ := json.Marshal(map[string]any{jsonErrorKey: "server is busy; try again shortly", "status": http.StatusServiceUnavailable})
	return body
}

// writeBusy sends the whole 503 answer and says the connection ends with it.
func writeBusy(w http.ResponseWriter, body []byte) {
	overbreak.NothingRan(w)
	w.Header().Set(headerContentType, jsonContentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Header().Set("Connection", "close")
	w.Header().Set(headerRetryAfter, strconv.Itoa(busyRetrySeconds))
	w.WriteHeader(http.StatusServiceUnavailable)
	// A client that left cannot be told more.
	_, _ = w.Write(body)
	_ = http.NewResponseController(w).Flush()
}

func writeAndDrop(w http.ResponseWriter, body []byte) {
	// Sent first: taking the connection drops a body still buffered. Where it
	// cannot be taken, BodyDeadline still ends it.
	writeBusy(w, body)
	control := http.NewResponseController(w)
	if conn, _, err := control.Hijack(); err == nil {
		_ = conn.Close()
	}
}
