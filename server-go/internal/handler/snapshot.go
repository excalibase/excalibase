package handler

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/service"
	"github.com/go-chi/chi/v5"
)

type SnapshotHandler struct{ svc *service.SnapshotService }

func NewSnapshotHandler(svc *service.SnapshotService) *SnapshotHandler {
	return &SnapshotHandler{svc: svc}
}

// Routes: a snapshot is streamed to the caller as it is dumped and kept
// nowhere, so two replicas need no shared volume (EXC-906). GET takes the
// same choices as query parameters so a plain browser link can download it.
func (h *SnapshotHandler) Routes(r chi.Router) {
	r.Post("/export", h.Export)
	r.Get("/export", h.Export)
}

func (h *SnapshotHandler) Export(w http.ResponseWriter, r *http.Request) {
	req, err := snapshotRequest(w, r)
	if err != nil {
		httpError(w, errInvalidRequestBody, http.StatusBadRequest)
		return
	}
	projectID := chi.URLParam(r, "projectId")
	export, err := h.svc.PrepareSnapshot(r.Context(), projectID, req)
	if errors.Is(err, service.ErrInvalidSnapshotRequest) {
		httpError(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err != nil {
		httpError(w, safeError(err), http.StatusInternalServerError)
		return
	}
	out := &downloadWriter{w: w, filename: export.Filename}
	if err := export.WriteTo(r.Context(), out); err != nil {
		log.Printf("ERROR: snapshot export for project %s: %v", projectID, err)
		if !out.started {
			httpError(w, "snapshot export failed", http.StatusInternalServerError)
			return
		}
		// The status went out with the first byte. Cutting the connection is
		// the only way the client can tell the dump is incomplete.
		panic(http.ErrAbortHandler)
	}
	out.start() // an empty dump is still a file
}

// snapshotRequest reads the export choices from the JSON body, or from the
// query on a GET.
func snapshotRequest(w http.ResponseWriter, r *http.Request) (domain.SnapshotExportRequest, error) {
	var req domain.SnapshotExportRequest
	if r.Method == http.MethodGet {
		return snapshotQuery(r.URL.Query())
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req)
	if errors.Is(err, io.EOF) {
		return req, nil
	}
	return req, err
}

func snapshotQuery(query url.Values) (domain.SnapshotExportRequest, error) {
	schemaOnly, err := optionalBool(query.Get("schemaOnly"))
	if err != nil {
		return domain.SnapshotExportRequest{}, err
	}
	dataOnly, err := optionalBool(query.Get("dataOnly"))
	if err != nil {
		return domain.SnapshotExportRequest{}, err
	}
	return domain.SnapshotExportRequest{
		Format: query.Get("format"), SchemaOnly: schemaOnly, DataOnly: dataOnly,
		Tables: query["tables"], ExcludeTables: query["excludeTables"],
	}, nil
}

func optionalBool(value string) (bool, error) {
	if value == "" {
		return false, nil
	}
	return strconv.ParseBool(value)
}

// downloadWriter sends the file headers with the first byte, so a dump that
// fails before printing anything can still answer with an error status.
type downloadWriter struct {
	w        http.ResponseWriter
	filename string
	started  bool
}

func (d *downloadWriter) Write(p []byte) (int, error) {
	d.start()
	return d.w.Write(p)
}

func (d *downloadWriter) start() {
	if d.started {
		return
	}
	d.started = true
	d.w.Header().Set("Content-Disposition", "attachment; filename="+d.filename)
	d.w.Header().Set("Content-Type", "application/octet-stream")
}
