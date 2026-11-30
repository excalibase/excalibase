// Package readiness answers whether this pod should be sent traffic.
//
// Liveness (/healthz) says the process runs and never looks at anything else:
// a failed liveness probe restarts the pod, which cannot fix a down database.
// Readiness is the other question: a pod that cannot reach the platform
// database, holds a sealed vault, or is shutting down must leave the Service
// so a request lands on a pod that can answer it.
package readiness

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"time"
)

// DefaultPingTimeout bounds the database check so a hung database turns a
// probe into a clean failure instead of a stuck request.
const DefaultPingTimeout = 2 * time.Second

// Pinger is the platform database.
type Pinger interface {
	PingContext(ctx context.Context) error
}

// VaultState is the in-process vault. Initialized is read with its error: a
// store failure must not be taken for "not initialized".
type VaultState interface {
	CheckInitialized() (bool, error)
	Sealed() bool
}

// Options tune what readiness requires.
type Options struct {
	// PingTimeout bounds the database check; zero means DefaultPingTimeout.
	PingTimeout time.Duration
	// SealedIsReady keeps a sealed vault ready. It is for manual unseal,
	// where an operator opens the vault through the Service: a pod that left
	// the Service for being sealed could never be unsealed.
	SealedIsReady bool
}

// Checker is the readiness check and its /readyz handler.
type Checker struct {
	db       Pinger
	vault    VaultState
	options  Options
	draining atomic.Bool
	// initializedSeen: the vault never un-initializes, so once it has been seen
	// initialized the store is not read again. That read borrows from the
	// request pool, and a probe that waits there fails under exactly the load
	// that fills it.
	initializedSeen atomic.Bool
	// reading is set while a store read is outstanding, so a hung store costs
	// one goroutine, not one per probe.
	reading atomic.Bool
	// lastRead is the newest completed read; a probe that arrives while another
	// read is outstanding answers from it instead of failing.
	lastRead atomic.Pointer[vaultRead]
}

// vaultRead is one completed read of the vault's initialized flag.
type vaultRead struct {
	initialized bool
	err         error
}

// New builds a Checker. vault is nil when the vault is remote: this pod does
// not hold it, so it has no sealed state to report.
func New(db Pinger, vault VaultState, options Options) *Checker {
	if options.PingTimeout <= 0 {
		options.PingTimeout = DefaultPingTimeout
	}
	return &Checker{db: db, vault: vault, options: options}
}

// Drain makes the pod not ready for the rest of its life. Shutdown calls it
// first, so the Service stops sending new requests while the ones in flight
// finish.
func (c *Checker) Drain() { c.draining.Store(true) }

const (
	reasonDraining    = "draining"
	reasonDatabase    = "database unavailable"
	reasonVaultSealed = "vault sealed"
	reasonVaultState  = "vault state unavailable"
)

// ServeHTTP answers 200 "ok" when ready and 503 with a short reason when not.
// The reason names the cause, never the underlying error.
func (c *Checker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if reason := c.notReadyReason(r.Context()); reason != "" {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(reason))
		return
	}
	_, _ = w.Write([]byte("ok"))
}

func (c *Checker) notReadyReason(ctx context.Context) string {
	if c.draining.Load() {
		return reasonDraining
	}
	pingCtx, cancel := context.WithTimeout(ctx, c.options.PingTimeout)
	defer cancel()
	if err := c.db.PingContext(pingCtx); err != nil {
		return reasonDatabase
	}
	return c.vaultReason(pingCtx)
}

func (c *Checker) vaultReason(ctx context.Context) string {
	if c.vault == nil || c.options.SealedIsReady {
		return ""
	}
	if !c.initializedSeen.Load() {
		initialized, err := c.readInitialized(ctx)
		if err != nil {
			return reasonVaultState
		}
		// An uninitialized vault is sealed too, and is how every first install
		// starts: the bootstrap Job initializes it through the Service.
		if !initialized {
			return ""
		}
		c.initializedSeen.Store(true)
	}
	if c.vault.Sealed() {
		return reasonVaultSealed
	}
	return ""
}

// readInitialized reads the vault's initialized flag within ctx. The store
// call takes no context, so it runs on its own goroutine and is abandoned when
// ctx ends; the reading flag keeps abandoned calls from piling up.
func (c *Checker) readInitialized(ctx context.Context) (bool, error) {
	if !c.reading.CompareAndSwap(false, true) {
		if last := c.lastRead.Load(); last != nil {
			return last.initialized, last.err
		}
		return false, errReadInProgress
	}
	done := make(chan vaultRead, 1)
	go func() {
		initialized, err := c.vault.CheckInitialized()
		read := vaultRead{initialized: initialized, err: err}
		c.lastRead.Store(&read)
		// Cleared before the answer is handed over: a probe that has its answer must find the
		// read finished, or the probe behind it would answer from this one.
		c.reading.Store(false)
		done <- read
	}()
	select {
	case got := <-done:
		return got.initialized, got.err
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

var errReadInProgress = errors.New("a vault state read is still outstanding")
