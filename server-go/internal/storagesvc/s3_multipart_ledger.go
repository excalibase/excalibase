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
// joined size again whatever was granted. A part check runs under an in-process
// lock only; the open-upload limit at the start of an upload is the one check
// taken under the store-backed lock across replicas.
type partLedger struct {
	mu    sync.Mutex
	links map[string]map[int32]linkHold
	// owner is the project each upload's links count against, and perProject how many links each project has out.
	owner      map[string]string
	perProject map[string]int
	// holds is the number of links in all; nextExpiry is no later than the first to expire.
	holds      int
	nextExpiry time.Time
	// limit overrides maxProjectHolds when set.
	limit int
}

type linkHold struct {
	size    int64
	expires time.Time
}

// maxProjectHolds bounds the links one project may have out: room for two uploads of the most parts one can
// have. A project at its bound is refused new links (retryable) rather than having holds dropped, so what a
// project fills can only hurt that project, and no hold that still counts is ever evicted.
const maxProjectHolds = 2 * MaxMultipartParts

func (l *partLedger) record(projectID, uploadID string, number int32, size int64, expires, now time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.links == nil {
		l.links = map[string]map[int32]linkHold{}
		l.owner = map[string]string{}
		l.perProject = map[string]int{}
	}
	if l.holds > 0 && !now.Before(l.nextExpiry) {
		l.sweep(now)
	}
	limit := l.limit
	if limit == 0 {
		limit = maxProjectHolds
	}
	if _, replaces := l.links[uploadID][number]; !replaces {
		if l.perProject[projectID] >= limit {
			return ErrTooManyPartLinks
		}
		l.holds++
		l.perProject[projectID]++
	}
	if l.links[uploadID] == nil {
		l.links[uploadID] = map[int32]linkHold{}
		l.owner[uploadID] = projectID
	}
	l.links[uploadID][number] = linkHold{size: size, expires: expires}
	if l.holds == 1 || expires.Before(l.nextExpiry) {
		l.nextExpiry = expires
	}
	return nil
}

func (l *partLedger) forget(uploadID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.holds -= len(l.links[uploadID])
	l.release(uploadID, len(l.links[uploadID]))
	delete(l.links, uploadID)
	delete(l.owner, uploadID)
}

// release gives back n of the links an upload's project has out.
func (l *partLedger) release(uploadID string, n int) {
	project, known := l.owner[uploadID]
	if !known {
		return
	}
	if l.perProject[project] -= n; l.perProject[project] <= 0 {
		delete(l.perProject, project)
	}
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
			l.holds--
			l.release(uploadID, 1)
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

// sweep drops every expired hold of every upload, and the uploads left empty:
// an upload that ended on another replica is never asked about here again, so
// nothing else would ever clear it.
func (l *partLedger) sweep(now time.Time) {
	var next time.Time
	l.holds = 0
	l.perProject = map[string]int{}
	for uploadID, holds := range l.links {
		for number, hold := range holds {
			if !hold.expires.After(now) {
				delete(holds, number)
				continue
			}
			l.holds++
			l.perProject[l.owner[uploadID]]++
			if next.IsZero() || hold.expires.Before(next) {
				next = hold.expires
			}
		}
		if len(holds) == 0 {
			delete(l.links, uploadID)
			delete(l.owner, uploadID)
		}
	}
	l.nextExpiry = next
}

func (l *partLedger) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.holds
}

// storedPartsTTL is how long another upload's stored parts are remembered when
// a part check counts what the project's open uploads hold.
const storedPartsTTL = 5 * time.Second

// storedPartsCache remembers the parts the store listed for an upload for a
// short while, so a burst of part checks does not list every open upload each
// time. A part that lands within the window is not seen until it ends; the
// check is an admission bound (Complete checks the joined size again), and the
// cross-replica bound was already approximate.
type storedPartsCache struct {
	mu      sync.Mutex
	entries map[string]storedParts
}

type storedParts struct {
	sizes   map[int32]int64
	expires time.Time
}

func (c *storedPartsCache) get(uploadID string, now time.Time) (map[int32]int64, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.entries[uploadID]
	if !ok || !entry.expires.After(now) {
		return nil, false
	}
	return entry.sizes, true
}

func (c *storedPartsCache) put(uploadID string, sizes map[int32]int64, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entries == nil {
		c.entries = map[string]storedParts{}
	}
	for id, entry := range c.entries {
		if !entry.expires.After(now) {
			delete(c.entries, id)
		}
	}
	c.entries[uploadID] = storedParts{sizes: sizes, expires: now.Add(storedPartsTTL)}
}

func (c *storedPartsCache) forget(uploadID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, uploadID)
}
