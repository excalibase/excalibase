package sshbastion

import (
	"io"
	"sync/atomic"
	"time"
)

// minIdleCheck keeps the idle check from spinning on a tiny timeout.
const minIdleCheck = 10 * time.Millisecond

// activity records when a forward last moved a byte either way.
type activity struct {
	last atomic.Int64
	now  func() time.Time
}

func newActivity() *activity {
	a := &activity{now: time.Now}
	a.touch()
	return a
}

func (a *activity) touch() { a.last.Store(a.now().UnixNano()) }

func (a *activity) idleFor() time.Duration {
	return a.now().Sub(time.Unix(0, a.last.Load()))
}

// reader marks activity on every read that returns bytes.
func (a *activity) reader(src io.Reader) io.Reader {
	return readerFunc(func(p []byte) (int, error) {
		n, err := src.Read(p)
		if n > 0 {
			a.touch()
		}
		return n, err
	})
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// closeWhenIdle calls closeAll once nothing moved for idle, checking a few
// times per idle period, and reports whether it did. It ends when done closes.
func (a *activity) closeWhenIdle(idle time.Duration, done <-chan struct{}, closeAll func()) bool {
	ticker := time.NewTicker(max(idle/4, minIdleCheck))
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return false
		case <-ticker.C:
			if a.idleFor() >= idle {
				closeAll()
				return true
			}
		}
	}
}
