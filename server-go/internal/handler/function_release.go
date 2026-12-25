package handler

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/k8s"
)

// releaseReadEvery is how long a read of this process's release is used before it is read again: a rollback
// renumbers it while the process runs (EXC-1290).
const releaseReadEvery = 30 * time.Second

// ReleaseSource reads which release this process is.
type ReleaseSource func(context.Context) (k8s.ReleaseStamp, error)

// SetRuntimeReleaseSource wires where the release the runtimes are set by is read.
func (h *FunctionHandler) SetRuntimeReleaseSource(source ReleaseSource) { h.releaseSource = source }

// releaseNow is the release, read again when the last read is old. A read that fails keeps the last one and
// is remembered as long, so a cluster that refuses the read is not asked on every call.
func (h *FunctionHandler) releaseNow() k8s.ReleaseStamp {
	h.releaseMu.Lock()
	defer h.releaseMu.Unlock()
	if h.releaseSource == nil || time.Since(h.releaseReadAt) < releaseReadEvery {
		return h.release
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	read, err := h.releaseSource(ctx)
	h.releaseReadAt = time.Now()
	if err != nil {
		log.Printf("WARN: read this process's release: %v", err)
		return h.release
	}
	h.release = read
	return read
}
