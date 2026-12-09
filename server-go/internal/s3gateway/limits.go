package s3gateway

import (
	"github.com/excalibase/provisioning-poc/internal/s3gateway/wire"
	"io"
	"net/http"
	"sync"
	"time"
)

const (
	defaultWriteStall = 30 * time.Second
	copyChunk         = 32 << 10
	// defaultPutDeadline is how long one put may take in all, however steadily its bytes move. It sits inside
	// the put's ticket (wire.TicketTTL, an hour) and the reaper's confirm window (55 minutes), so a put whose
	// bytes all arrive can still be confirmed; a slower one is cut, and its client is told, while it is
	// still sending, instead of being refused after the last byte. Larger objects belong in a multipart upload.
	defaultPutDeadline = 45 * time.Minute
	// defaultDeleteBodyDeadline is how long a DeleteObjects body may take to arrive. The request's grant
	// lives wire.GrantTTL from authentication, so a body slower than that would be read in full and then
	// refused; this cuts it first and keeps a trickling client from holding a slot.
	defaultDeleteBodyDeadline = wire.GrantTTL * 2 / 3
)

// keyCap bounds the requests one access key has in flight, so a single
// customer cannot hold every slot the gateway has.
type keyCap struct {
	mu    sync.Mutex
	limit int
	busy  map[string]int
}

func newKeyCap(limit int) *keyCap {
	return &keyCap{limit: limit, busy: map[string]int{}}
}

// acquire takes one of the key's slots; release gives it back.
func (k *keyCap) acquire(accessKeyID string) (release func(), ok bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.busy[accessKeyID] >= k.limit {
		return nil, false
	}
	k.busy[accessKeyID]++
	return func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		if k.busy[accessKeyID]--; k.busy[accessKeyID] <= 0 {
			delete(k.busy, accessKeyID)
		}
	}, true
}

// copyStalling copies src to w and gives the client stall to accept each
// chunk, renewed per chunk, and flushes each chunk so a pause in the source
// never leaves bytes waiting in a buffer: a transfer may take as long as it likes while it
// moves, and one whose reader stops is cut.
func copyStalling(w http.ResponseWriter, src io.Reader, stall time.Duration) error {
	controller := http.NewResponseController(w)
	buffer := make([]byte, copyChunk)
	for {
		read, readErr := src.Read(buffer)
		if read > 0 {
			_ = controller.SetWriteDeadline(time.Now().Add(stall))
			if _, err := w.Write(buffer[:read]); err != nil {
				return err
			}
			_ = controller.Flush()
		}
		if readErr == io.EOF {
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
}
