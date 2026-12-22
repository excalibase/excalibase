package handler

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

// A held backup is downloaded through the platform's own address (EXC-1136), so no link names the backup store. The
// link's token is the credential; the bytes are read from the store as the client takes them.

const (
	heldDownloadRoute = "/storage/v1/object/held-backup/{orgId}/{backupId}"
	// A download holds a slot for as long as it runs: this many per pod, and this many of one org.
	heldDownloadsPerPod = 4
	heldDownloadsPerOrg = 1
	errHeldUnreadable   = "the backup could not be read; try again in a moment"
	errHeldBusy         = "too many backup downloads are running; try again in a moment"
)

// LinkRoutes mounts the served download. Mount with the public routes; without actions there is none.
func (h *RetainedBackupsHandler) LinkRoutes(r chi.Router) {
	if h.actions == nil {
		return
	}
	r.Get(heldDownloadRoute, h.ServeDownload)
	r.Head(heldDownloadRoute, h.ServeDownload)
}

// ServeDownload answers a held-backup link with the file, whole or by one range.
func (h *RetainedBackupsHandler) ServeDownload(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	backupID := chi.URLParam(r, heldBackupIDParam)
	target, err := h.actions.AuthorizeDownload(r.Context(), service.HeldServeRequest{
		OrgID: chi.URLParam(r, heldBackupsOrgParam), BackupID: backupID, Exp: q.Get("exp"), Sig: q.Get("sig"), ClientIP: clientIP(r)})
	if err != nil {
		heldDownloadError(w, backupID, err)
		return
	}
	headers := objectHeaders{Download: true, CacheControl: "private, no-store", Filename: target.Filename}
	if r.Method == http.MethodHead {
		writeObject(w, r, target.Stat, headers)
		return
	}
	release, ok := h.downloads.take(target.OrgID)
	if !ok {
		w.Header().Set(headerRetryAfter, "5")
		httpError(w, errHeldBusy, http.StatusServiceUnavailable)
		return
	}
	defer release()
	h.streamHeld(w, r, target, headers)
}

func (h *RetainedBackupsHandler) streamHeld(w http.ResponseWriter, r *http.Request, target *service.HeldDownloadTarget, headers objectHeaders) {
	stall := h.downloadStall
	if stall == 0 {
		stall = linkReadStall
	}
	rangeHeader := heldRange(r, target.Stat.ETag)
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	obj, err := target.Open(ctx, rangeHeader)
	if errors.Is(err, storagesvc.ErrRangeNotSatisfiable) {
		w.Header().Set("Content-Range", "bytes */"+strconv.FormatInt(target.Stat.ContentLength, 10))
	}
	if err != nil {
		heldDownloadError(w, target.BackupID, err)
		return
	}
	h.actions.RecordDownloadStart(r.Context(), target, clientIP(r), rangeHeader)
	obj.Body = &storeStallReader{ReadCloser: obj.Body, cancel: cancel, stall: stall}
	client := &clientStallWriter{ResponseWriter: w, control: http.NewResponseController(w), stall: stall}
	// writeObject judges If-None-Match on the request's Range, so it sees the one actually used.
	served := r.Clone(r.Context())
	served.Header.Set(headerRange, rangeHeader)
	writeObject(client, served, obj, headers)
	log.Printf("held backup %s of org %s: sent %d of %d bytes", target.BackupID, target.OrgID, client.sent, obj.ContentLength)
}

// heldRange is the Range to read: the one single-range form, and only while If-Range (when sent) names this object.
func heldRange(r *http.Request, etag string) string {
	if ifRange := r.Header.Get("If-Range"); ifRange != "" && ifRange != `"`+etag+`"` {
		return ""
	}
	return readRequest(r).Range
}

// heldDownloadError answers a download that did not open. Every refusal is the same 404; a failed read says only
// that it failed.
func heldDownloadError(w http.ResponseWriter, backupID string, err error) {
	switch {
	case errors.Is(err, service.ErrHeldLinkNotFound), errors.Is(err, storagesvc.ErrObjectNotFound):
		httpError(w, errLinkNotFound, http.StatusNotFound)
	case errors.Is(err, storagesvc.ErrRangeNotSatisfiable):
		httpError(w, "range not satisfiable", http.StatusRequestedRangeNotSatisfiable)
	default:
		log.Printf("ERROR: download of held backup %s: %v", backupID, err)
		httpError(w, errHeldUnreadable, http.StatusServiceUnavailable)
	}
}

// heldDownloadSlots counts the downloads running in this pod. The zero value is ready.
type heldDownloadSlots struct {
	mu    sync.Mutex
	total int
	byOrg map[string]int
}

func (s *heldDownloadSlots) take(orgID string) (release func(), ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.total >= heldDownloadsPerPod || s.byOrg[orgID] >= heldDownloadsPerOrg {
		return nil, false
	}
	if s.byOrg == nil {
		s.byOrg = map[string]int{}
	}
	s.total++
	s.byOrg[orgID]++
	return func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.total--
		if s.byOrg[orgID]--; s.byOrg[orgID] == 0 {
			delete(s.byOrg, orgID)
		}
	}, true
}

// storeStallReader cancels the store's request when one read brings nothing for the stall time.
type storeStallReader struct {
	io.ReadCloser
	cancel context.CancelFunc
	stall  time.Duration
}

func (s *storeStallReader) Read(p []byte) (int, error) {
	timer := time.AfterFunc(s.stall, s.cancel)
	defer timer.Stop()
	return s.ReadCloser.Read(p)
}

// clientStallWriter gives the client the stall time to take each next piece, however long the whole file takes.
// The server lifts the deadline itself when the request ends.
type clientStallWriter struct {
	http.ResponseWriter
	control *http.ResponseController
	stall   time.Duration
	sent    int64
}

func (c *clientStallWriter) Write(p []byte) (int, error) {
	_ = c.control.SetWriteDeadline(time.Now().Add(c.stall))
	n, err := c.ResponseWriter.Write(p)
	c.sent += int64(n)
	return n, err
}
