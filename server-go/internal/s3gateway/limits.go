package s3gateway

import (
	"io"
	"net/http"
	"sync"
	"time"
)

const (
	defaultWriteStall = 30 * time.Second
	copyChunk         = 32 << 10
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
