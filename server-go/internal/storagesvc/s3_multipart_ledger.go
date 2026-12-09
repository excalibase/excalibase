package storagesvc

import (
	"sync"
	"time"
)

// partLedger remembers the part links a service has handed out, so parts still
// uploading count toward the caps like the parts already stored: SDKs send
// parts in parallel, and a check against what is stored alone passes every one
// of them. A link counts until it expires, and it is kept past the link's own
// expiry for as long as a part can still be in flight (the store checks a link
// only when the request starts), so by then the part has landed (and is listed)
// or never will. It is per process: replicas each keep their own (so across
// replicas parts in flight are not seen until stored), and Complete checks the
// joined size again whatever was granted. The limits on open uploads and the
// project quota are checked under a store-backed lock where the store has one.
type partLedger struct {
	mu    sync.Mutex
	links map[string]map[int32]linkHold
}

type linkHold struct {
	size    int64
	expires time.Time
}

func (l *partLedger) record(uploadID string, number int32, size int64, expires time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.links == nil {
		l.links = map[string]map[int32]linkHold{}
	}
	if l.links[uploadID] == nil {
		l.links[uploadID] = map[int32]linkHold{}
	}
	l.links[uploadID][number] = linkHold{size: size, expires: expires}
}

func (l *partLedger) forget(uploadID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.links, uploadID)
}

// held is what the upload holds besides part skip: each part number counts as the size of the latest
// unexpired link for it, or else as stored.
func (l *partLedger) held(uploadID string, stored map[int32]int64, skip int32, now time.Time) int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	sizes := make(map[int32]int64, len(stored))
	for number, size := range stored {
		sizes[number] = size
	}
	for number, hold := range l.links[uploadID] {
		if !hold.expires.After(now) {
			delete(l.links[uploadID], number)
			continue
		}
		sizes[number] = hold.size
	}
	var total int64
	for number, size := range sizes {
		if number != skip {
			total += size
		}
	}
	return total
}
