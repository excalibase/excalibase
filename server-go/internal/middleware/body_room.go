package middleware

import (
	"io"
	"net/http"
	"time"
)

// BodyRoom bounds, in bytes, what the running requests of a route may hold in bodies.
type BodyRoom struct {
	PerAddress, InAll int
	// A body of at most Small bytes may also use this much room beyond the above.
	Small, SmallPerAddress, SmallInAll int
	Largest                            int // the longest body the route takes
	PerCall                            int // what a call costs beside its body
}

func (room BodyRoom) weigh(declared int64) (weight, perAddress, inAll int) {
	if declared < 0 || declared > int64(room.Largest) {
		declared = int64(room.Largest) // no declared length, or one the handler refuses
	}
	weight, perAddress, inAll = int(declared)+room.PerCall, room.PerAddress, room.InAll
	if declared <= int64(room.Small) {
		perAddress, inAll = perAddress+room.SmallPerAddress, inAll+room.SmallInAll
	}
	return weight, perAddress, inAll
}

// LimitBodyBytesInProgress holds room for a request's body from its start until
// the request ends. A request there is no room for is answered 503 before any of
// it is kept.
func LimitBodyBytesInProgress(room BodyRoom, address func(*http.Request) string) func(http.Handler) http.Handler {
	counted := &inProgress{open: map[string]int{}}
	readingOut := make(chan struct{}, refusalsReadOut)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.ContentLength == 0 {
				next.ServeHTTP(w, r)
				return
			}
			from := address(r)
			weight, perAddress, inAll := room.weigh(r.ContentLength)
			if !counted.enter(from, weight, perAddress, inAll) {
				refuseAndReadOut(w, r, readingOut, int64(room.Largest))
				return
			}
			defer counted.leave(from, weight)
			next.ServeHTTP(w, r)
		})
	}
}

const (
	// refusalsReadOut is how many refused callers are read out at once.
	refusalsReadOut = 256
	// readOutTime fits 1 MiB at 1 Mbit a second.
	readOutTime = 10 * time.Second
)

// refuseAndReadOut answers 503, then reads what the caller is still sending and
// keeps none of it: a connection closed over unread bytes can lose the answer on
// its way. Past refusalsReadOut at once the connection is dropped instead.
func refuseAndReadOut(w http.ResponseWriter, r *http.Request, readingOut chan struct{}, largest int64) {
	select {
	case readingOut <- struct{}{}:
		defer func() { <-readingOut }()
	default:
		refuseBusy(w)
		return
	}
	control := http.NewResponseController(w)
	if control.EnableFullDuplex() != nil || control.SetReadDeadline(time.Now().Add(readOutTime)) != nil {
		refuseBusy(w)
		return
	}
	writeBusy(w, busyBody())
	// The caller has its answer; how the rest of its body ends does not matter.
	_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, largest))
}
