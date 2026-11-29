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
	return c.vaultReason()
}

func (c *Checker) vaultReason() string {
	if c.vault == nil || c.options.SealedIsReady {
		return ""
	}
	initialized, err := c.vault.CheckInitialized()
	if err != nil {
		return reasonVaultState
	}
	// An uninitialized vault is sealed too, and is how every first install
	// starts: the bootstrap Job initializes it through the Service.
	if initialized && c.vault.Sealed() {
		return reasonVaultSealed
	}
	return ""
}
