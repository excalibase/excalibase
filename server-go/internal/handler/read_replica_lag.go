package handler

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// lagKeptFor is how long a read lag is reused: Studio lists often, and each read is a query on the replica.
const lagKeptFor = 15 * time.Second

// lagReader reads the lag of running replicas, all at once, and keeps each answer for lagKeptFor. An answer that
// failed is not kept, so a replica that was briefly unreachable is asked again at the next list.
type lagReader struct {
	api ReplicaAPI
	now func() time.Time

	mu   sync.Mutex
	kept map[string]keptLag
}

type keptLag struct {
	lag *domain.ReplicaLag
	at  time.Time
}

func newLagReader(api ReplicaAPI) lagReader {
	return lagReader{api: api, now: time.Now, kept: map[string]keptLag{}}
}

// readAll answers one lag per replica, in order; nil for one that is not running or could not be asked.
func (l *lagReader) readAll(ctx context.Context, replicas []*domain.DatabaseInstance) []*domain.ReplicaLag {
	lags := make([]*domain.ReplicaLag, len(replicas))
	var wg sync.WaitGroup
	for index, replica := range replicas {
		if replica.Status != string(domain.StatusActive) {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			lags[index] = l.read(ctx, replica)
		}()
	}
	wg.Wait()
	return lags
}

func (l *lagReader) read(ctx context.Context, replica *domain.DatabaseInstance) *domain.ReplicaLag {
	if lag := l.keptFor(replica.ProjectID); lag != nil {
		return lag
	}
	lag, err := l.api.ReplicaLag(ctx, replica)
	if err != nil {
		log.Printf("read replica %s: lag unavailable: %v", replica.ProjectID, err)
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	l.kept[replica.ProjectID] = keptLag{lag: lag, at: now}
	l.evictExpired(now)
	return lag
}

// evictExpired drops what is past its window, so the cache holds only replicas read in the last lagKeptFor and a
// deleted replica does not stay in it. The caller holds the lock.
func (l *lagReader) evictExpired(now time.Time) {
	for projectID, held := range l.kept {
		if now.Sub(held.at) >= lagKeptFor {
			delete(l.kept, projectID)
		}
	}
}

func (l *lagReader) keptFor(projectID string) *domain.ReplicaLag {
	l.mu.Lock()
	defer l.mu.Unlock()
	held, ok := l.kept[projectID]
	if !ok || l.now().Sub(held.at) >= lagKeptFor {
		return nil
	}
	return held.lag
}
