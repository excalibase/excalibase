package handler

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/importrun"
	"github.com/excalibase/provisioning-poc/internal/projectdb"
	"github.com/excalibase/provisioning-poc/internal/storage"
	"github.com/excalibase/provisioning-poc/internal/tableimport"
)

// Studio's table import (EXC-368): POST /api/schema/{projectId}/import/preview
// reads the first rows and suggests columns; POST .../import creates or
// appends to a table in one transaction. Both parse the file here; nothing
// the browser says about it is believed.

const (
	auditActionTableImport = "table.import"
	auditResourceTable     = "table"
	// importSlots bounds concurrent imports per replica: a workbook is
	// parsed in memory, and the control plane runs in 512 MiB.
	importSlots = 2
	// uploadSlots bounds the uploads arriving at once per replica: each is a file on its disk.
	uploadSlots    = 8
	importDeadline = 15 * time.Minute
	// uploadDeadline is how long the whole request body may take to arrive.
	uploadDeadline = 10 * time.Minute
	// importLockTimeout bounds taking or giving back the project's shared lock.
	importLockTimeout = 10 * time.Second
	spoolPattern      = "excalibase-import-"
	// multipartSlack covers the form's boundaries and the options part.
	multipartSlack   = 1 << 20
	maxOptionsBytes  = 256 << 10
	sourceUpload     = "upload"
	sourceSheets     = "google_sheets"
	formFieldFile    = "file"
	formFieldOptions = "options"
	importBusy       = "another import is running; try again in a moment"
)

// TableLoader loads rows into a project's database.
type TableLoader interface {
	Load(ctx context.Context, projectID string, opts tableimport.Options, src tableimport.RecordReader, estimatedBytes int64, hooks tableimport.Hooks) (tableimport.Result, error)
}

// ImportLimits is a project's import allowance, from its plan.
type ImportLimits func(ctx context.Context, projectID string) (tableimport.Limits, error)

// SheetFetcher downloads a Google Sheet's CSV export.
type SheetFetcher interface {
	Fetch(ctx context.Context, ref tableimport.SheetRef, maxBytes int64) (io.ReadCloser, error)
}

type TableImportHandler struct {
	target TableLoader
	limits ImportLimits
	sheets SheetFetcher
	audit  auditWriter
	slots  chan struct{}
	// uploads is held while a request body arrives, slots only once it is here.
	uploads chan struct{}
	// busy holds the projects with an import or preview running, so one
	// project cannot hold every slot of the replica.
	mu   sync.Mutex
	busy map[string]bool
	// lock is the same claim across replicas; nil with one replica, where the in-process claim is the whole claim.
	lock func(key int64) storage.LeaderLock
	// runs loads apart from the request, so a long import outlives the proxy's limit (EXC-1179).
	runs *importrun.Runner
	// announce tells the data API the schema changed once a load ends; nil when nothing listens.
	announce func(ctx context.Context, projectID string)
}

// SetProjectLock makes the one-import-per-project claim hold on every replica.
func (h *TableImportHandler) SetProjectLock(lock func(key int64) storage.LeaderLock) { h.lock = lock }

func importLockKey(projectID string) int64 { return storage.LockKey("table-import:", projectID) }

// importRunning is the refusal a second import of a project gets.
const importRunning = "an import into this project is already running; try again when it finishes"

func NewTableImportHandler(target TableLoader, limits ImportLimits, sheets SheetFetcher, audit auditWriter) *TableImportHandler {
	h := &TableImportHandler{target: target, limits: limits, sheets: sheets, audit: audit,
		slots: make(chan struct{}, importSlots), uploads: make(chan struct{}, uploadSlots), busy: map[string]bool{}}
	h.SetRuns(importrun.NewMemoryStore(), nil)
	return h
}

func (h *TableImportHandler) claimProject(projectID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.busy[projectID] {
		return false
	}
	h.busy[projectID] = true
	return true
}

func (h *TableImportHandler) releaseProject(projectID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.busy, projectID)
}

// SweepImportSpool removes spool files a crashed process left in dir.
func SweepImportSpool(dir string) {
	leftovers, _ := filepath.Glob(filepath.Join(dir, spoolPattern+"*"))
	for _, path := range leftovers {
		if err := os.Remove(path); err != nil {
			log.Printf("WARN: remove import spool %s: %v", path, err)
		}
	}
}

// readSettings are what the reader needs to find rows: which sheet, which
// separator, whether the first row is a header.
type readSettings struct {
	HasHeader  bool     `json:"hasHeader"`
	Delimiter  string   `json:"delimiter,omitempty"`
	Sheet      string   `json:"sheet,omitempty"`
	NullTokens []string `json:"nullTokens,omitempty"`
}

type sheetsRequest struct {
	SheetsURL string               `json:"sheetsUrl"`
	Options   *tableimport.Options `json:"options,omitempty"`
	readSettings
}

// openedSource is a parsed file ready to be read row by row.
type openedSource struct {
	src       tableimport.RecordReader
	format    tableimport.Format
	delimiter rune
	sheets    []string
	sheet     string
	origin    string
	// size is the spooled file's length; 0 when the file was streamed.
	size  int64
	close func()
}

type previewResponse struct {
	tableimport.PreviewResult
	Format    tableimport.Format `json:"format"`
	Delimiter string             `json:"delimiter,omitempty"`
	Sheets    []string           `json:"sheets,omitempty"`
	Sheet     string             `json:"sheet,omitempty"`
	HasHeader bool               `json:"hasHeader"`
	Limits    tableimport.Limits `json:"limits"`
}

// acquire takes the project's claim, waits for the request body to be on disk and only then takes one
// of the replica's import slots, so a slow upload holds up its own project alone (EXC-1255). The body
// may take uploadDeadline to arrive. r.Body becomes the received file. It returns what gives everything
// back, nil when the request was refused.
func (h *TableImportHandler) acquire(w http.ResponseWriter, r *http.Request, maxBody int64) func() {
	projectID := chi.URLParam(r, "projectId")
	if !h.claimProject(projectID) {
		httpError(w, importRunning, http.StatusTooManyRequests)
		return nil
	}
	body := h.receive(w, r, maxBody)
	if body == nil {
		h.releaseProject(projectID)
		return nil
	}
	select {
	case h.slots <- struct{}{}:
	default:
		_ = body.Close()
		h.releaseProject(projectID)
		httpError(w, importBusy, http.StatusTooManyRequests)
		return nil
	}
	r.Body = body
	return func() {
		_ = body.Close()
		<-h.slots
		h.releaseProject(projectID)
	}
}

// receive spools the request body, nil after answering the request when it cannot.
func (h *TableImportHandler) receive(w http.ResponseWriter, r *http.Request, maxBody int64) *os.File {
	select {
	case h.uploads <- struct{}{}:
	default:
		httpError(w, importBusy, http.StatusTooManyRequests)
		return nil
	}
	defer func() { <-h.uploads }()
	// Not every writer supports deadlines (tests' recorders); the edge's own timeout still applies then.
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(uploadDeadline))
	body, _, err := spool(http.MaxBytesReader(w, r.Body, maxBody), maxBody)
	if err == nil {
		_, err = body.Seek(0, io.SeekStart)
	}
	if err != nil {
		writeImportError(w, err)
		return nil
	}
	// The open handle keeps the content; without a name nothing is left to clean up.
	_ = os.Remove(body.Name())
	return body
}

// lockAcrossReplicas returns what releases the project's shared lock, nil after
// answering the request when it is held or cannot be read. It is taken once the
// file is on disk, so a slow upload never holds the lock or its connection.
func (h *TableImportHandler) lockAcrossReplicas(w http.ResponseWriter, r *http.Request, projectID string) func() {
	if h.lock == nil {
		return func() {
			// one replica: the in-process claim is the whole claim.
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), importLockTimeout)
	defer cancel()
	lease, got, err := storage.AcquireQueued(ctx, h.lock(importLockKey(projectID)))
	if err != nil {
		log.Printf("ERROR: import lock for %s: %v", safeLog(projectID), err)
		httpError(w, msgImportNotStarted, http.StatusServiceUnavailable)
		return nil
	}
	if !got {
		httpError(w, importRunning, http.StatusTooManyRequests)
		return nil
	}
	return func() {
		releaseCtx, stop := context.WithTimeout(context.WithoutCancel(r.Context()), importLockTimeout)
		defer stop()
		if err := lease.Release(releaseCtx); err != nil {
			log.Printf("ERROR: release import lock for %s: %v", safeLog(projectID), err)
		}
	}
}

func (h *TableImportHandler) projectLimits(w http.ResponseWriter, r *http.Request) (tableimport.Limits, bool) {
	lim, err := h.limits(r.Context(), chi.URLParam(r, "projectId"))
	if err != nil {
		log.Printf("ERROR: import limits for %s: %v", safeLog(chi.URLParam(r, "projectId")), err)
		httpError(w, "the project's plan could not be resolved; try again", http.StatusServiceUnavailable)
		return tableimport.Limits{}, false
	}
	return lim, true
}

// Limits answers the plan's import allowance, so Studio can show it before a file is chosen.
func (h *TableImportHandler) Limits(w http.ResponseWriter, r *http.Request) {
	lim, ok := h.projectLimits(w, r)
	if !ok {
		return
	}
	writeJSON(w, lim.ForUpload())
}

// limitsFor narrows the plan's allowance for a request that carries the file
// itself; a JSON request only names a Google Sheet.
func limitsFor(r *http.Request, plan tableimport.Limits) tableimport.Limits {
	if mediaType, _, err := mime.ParseMediaType(r.Header.Get(hdrContentType)); err == nil && mediaType == mimeJSON {
		return plan
	}
	return plan.ForUpload()
}

// Preview answers the first rows with suggested names and types.
func (h *TableImportHandler) Preview(w http.ResponseWriter, r *http.Request) {
	lim, ok := h.projectLimits(w, r)
	if !ok {
		return
	}
	lim = limitsFor(r, lim)
	release := h.acquire(w, r, lim.MaxBytes+multipartSlack)
	if release == nil {
		return
	}
	defer release()
	opened, settings, _, err := h.openRequest(r, lim, false)
	if err != nil {
		writeImportError(w, err)
		return
	}
	defer opened.close()
	result, err := tableimport.Preview(opened.src, tableimport.PreviewOptions{HasHeader: settings.HasHeader, NullTokens: settings.NullTokens})
	if err != nil {
		writeImportError(w, err)
		return
	}
	writeJSON(w, previewResponse{
		PreviewResult: result, Format: opened.format, Delimiter: delimiterName(opened),
		Sheets: opened.sheets, Sheet: opened.sheet, HasHeader: settings.HasHeader, Limits: lim,
	})
}

// openRequest reads a multipart upload or a JSON Google Sheets request. For an
// import (needOptions) the options must come first and are validated before a
// byte of the file is read, and the whole file is spooled to disk before the
// load: the tenant ends a transaction left idle for its statement timeout, so
// a slow upload must never be read while one is open.
func (h *TableImportHandler) openRequest(r *http.Request, lim tableimport.Limits, needOptions bool) (*openedSource, readSettings, *tableimport.Options, error) {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return nil, readSettings{}, nil, badRequest("send the file as multipart/form-data or a Google Sheets link as JSON")
	}
	if mediaType == "application/json" {
		return h.openSheets(r, lim, needOptions)
	}
	if mediaType != "multipart/form-data" {
		return nil, readSettings{}, nil, badRequest("send the file as multipart/form-data or a Google Sheets link as JSON")
	}
	return h.openUpload(r, lim, needOptions)
}

func (h *TableImportHandler) openSheets(r *http.Request, lim tableimport.Limits, needOptions bool) (*openedSource, readSettings, *tableimport.Options, error) {
	var req sheetsRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, maxOptionsBytes)).Decode(&req); err != nil {
		return nil, readSettings{}, nil, badRequest("invalid request body")
	}
	settings := req.readSettings
	if needOptions {
		if req.Options == nil {
			return nil, settings, nil, badRequest("options are required")
		}
		if err := req.Options.Validate(lim); err != nil {
			return nil, settings, nil, badRequest(err.Error())
		}
		settings = settingsOf(*req.Options)
	}
	ref, err := tableimport.ParseSheetsURL(req.SheetsURL)
	if err != nil {
		return nil, settings, nil, badRequest(err.Error())
	}
	if h.sheets == nil {
		return nil, settings, nil, errSheetsUnavailable
	}
	body, err := h.sheets.Fetch(r.Context(), ref, lim.MaxBytes)
	if err != nil {
		return nil, settings, nil, err
	}
	opened, err := openFile(body, lim, settings, needOptions)
	if err != nil {
		body.Close()
		return nil, settings, nil, err
	}
	if opened.format != tableimport.FormatCSV {
		opened.close()
		body.Close()
		return nil, settings, nil, tableimport.ErrUnsupportedFormat
	}
	// A streamed preview still reads from the body; close it with the source.
	closeFile := opened.close
	opened.close = func() { closeFile(); body.Close() }
	opened.origin = sourceSheets
	return opened, settings, req.Options, nil
}

func settingsOf(opts tableimport.Options) readSettings {
	return readSettings{HasHeader: opts.HasHeader, Delimiter: opts.Delimiter, Sheet: opts.Sheet, NullTokens: opts.NullTokens}
}

// openUpload walks the form in order: small fields first, the file last,
// so the file can stream straight into the parser.
func (h *TableImportHandler) openUpload(r *http.Request, lim tableimport.Limits, needOptions bool) (*openedSource, readSettings, *tableimport.Options, error) {
	reader, err := r.MultipartReader()
	if err != nil {
		return nil, readSettings{}, nil, badRequest("send the file as multipart/form-data")
	}
	var settings readSettings
	var opts *tableimport.Options
	for {
		part, err := reader.NextPart()
		if err != nil {
			return nil, settings, nil, uploadError(err, "the form has no file")
		}
		if part.FormName() == formFieldFile {
			if needOptions && opts == nil {
				return nil, settings, nil, badRequest("send the options before the file")
			}
			opened, err := openFile(part, lim, settings, needOptions)
			return opened, settings, opts, err
		}
		if err := readField(part, &settings, &opts, lim); err != nil {
			return nil, settings, nil, err
		}
	}
}

func uploadError(err error, fallback string) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return tableimport.ErrFileTooLarge
	}
	return badRequest(fallback)
}

func readField(part *multipart.Part, settings *readSettings, opts **tableimport.Options, lim tableimport.Limits) error {
	value, err := io.ReadAll(io.LimitReader(part, maxOptionsBytes))
	if err != nil {
		return uploadError(err, "the form could not be read")
	}
	if *opts != nil && part.FormName() != formFieldOptions {
		return nil // the validated options already say how to read the file
	}
	switch part.FormName() {
	case "hasHeader":
		settings.HasHeader = string(value) == "true"
	case "delimiter":
		settings.Delimiter = string(value)
	case "sheet":
		settings.Sheet = string(value)
	case formFieldOptions:
		var parsed tableimport.Options
		if err := json.Unmarshal(value, &parsed); err != nil {
			return badRequest("options are not valid JSON")
		}
		if err := parsed.Validate(lim); err != nil {
			return badRequest(err.Error())
		}
		*opts = &parsed
		*settings = settingsOf(parsed)
	}
	return nil
}

// openFile decides the format from the file's own bytes. With spoolAll the
// whole file is written to disk first; otherwise a CSV is streamed and only a
// workbook (which needs random access) is spooled.
func openFile(body io.Reader, lim tableimport.Limits, settings readSettings, spoolAll bool) (*openedSource, error) {
	if spoolAll {
		return spoolAndOpen(body, lim.MaxBytes, lim, settings)
	}
	buffered := bufio.NewReaderSize(body, tableimport.SniffBytes)
	head, err := buffered.Peek(tableimport.SniffBytes)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, bufio.ErrBufferFull) {
		return nil, uploadError(err, "the file could not be read")
	}
	format, err := tableimport.DetectFormat(head)
	if err != nil {
		return nil, err
	}
	if format == tableimport.FormatXLSX {
		return spoolAndOpen(buffered, lim.MaxXLSXBytes, lim, settings)
	}
	return openCSV(buffered, head, 0, keepOpen, lim, settings)
}

func spoolAndOpen(body io.Reader, limit int64, lim tableimport.Limits, settings readSettings) (*openedSource, error) {
	file, size, err := spool(body, limit)
	if err != nil {
		return nil, err
	}
	opened, err := openSpooled(file, size, lim, settings)
	if err != nil {
		discard(file)
		return nil, err
	}
	return opened, nil
}

// keepOpen is the close of a streamed body, which its owner closes.
func keepOpen() {
	// nothing is spooled, so nothing is left to remove
}

// openSpooled opens a file already on disk; its close removes it.
func openSpooled(file *os.File, size int64, lim tableimport.Limits, settings readSettings) (*openedSource, error) {
	head := make([]byte, tableimport.SniffBytes)
	n, err := file.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("read spooled upload: %w", err)
	}
	format, err := tableimport.DetectFormat(head[:n])
	if err != nil {
		return nil, err
	}
	if format == tableimport.FormatXLSX {
		if size > lim.MaxXLSXBytes {
			return nil, tableimport.ErrFileTooLarge
		}
		return openWorkbook(file, size, lim, settings.Sheet)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("rewind spooled upload: %w", err)
	}
	return openCSV(file, head[:n], size, func() { discard(file) }, lim, settings)
}

func openCSV(body io.Reader, head []byte, size int64, closeFn func(), lim tableimport.Limits, settings readSettings) (*openedSource, error) {
	delimiter := tableimport.SniffDelimiter(head)
	if settings.Delimiter != "" {
		var err error
		if delimiter, err = tableimport.ParseDelimiter(settings.Delimiter); err != nil {
			return nil, badRequest(err.Error())
		}
	}
	src, err := tableimport.NewCSVSource(body, delimiter, lim)
	if err != nil {
		return nil, err
	}
	return &openedSource{src: src, format: tableimport.FormatCSV, delimiter: delimiter, origin: sourceUpload, size: size, close: closeFn}, nil
}

// spool copies body to a private temp file (0600), refusing past limit.
func spool(body io.Reader, limit int64) (*os.File, int64, error) {
	file, err := os.CreateTemp("", spoolPattern+"*")
	if err != nil {
		return nil, 0, fmt.Errorf("spool upload: %w", err)
	}
	written, err := io.Copy(file, io.LimitReader(body, limit+1))
	if err != nil {
		discard(file)
		return nil, 0, uploadError(err, "the file could not be read")
	}
	if written > limit {
		discard(file)
		return nil, 0, tableimport.ErrFileTooLarge
	}
	return file, written, nil
}

func discard(file *os.File) {
	_ = file.Close()
	_ = os.Remove(file.Name())
}

// openWorkbook reads a spooled workbook; a zip needs random access.
func openWorkbook(file *os.File, size int64, lim tableimport.Limits, sheet string) (*openedSource, error) {
	book, err := tableimport.OpenXLSX(file.Name(), lim)
	if err != nil {
		discard(file)
		return nil, err
	}
	src, err := book.Source(sheet)
	if err != nil {
		_ = book.Close()
		discard(file)
		return nil, err
	}
	chosen := sheet
	if chosen == "" {
		chosen = book.Sheets()[0]
	}
	return &openedSource{
		src: src, format: tableimport.FormatXLSX, sheets: book.Sheets(), sheet: chosen, origin: sourceUpload, size: size,
		close: func() { _ = book.Close(); discard(file) },
	}, nil
}

func delimiterName(opened *openedSource) string {
	switch {
	case opened.format != tableimport.FormatCSV:
		return ""
	case opened.delimiter == '\t':
		return "tab"
	default:
		return string(opened.delimiter)
	}
}

type requestError struct{ msg string }

func (e *requestError) Error() string { return e.msg }

func badRequest(msg string) error { return &requestError{msg: msg} }

var errSheetsUnavailable = errors.New("importing from Google Sheets is not available on this platform")

// importStatus maps a refusal to its status; anything unknown is a 500 with
// no detail.
func importStatus(err error) (int, bool) {
	var reqErr *requestError
	var fileErr *tableimport.FileError
	var rowErrs *tableimport.RowErrors
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		return http.StatusRequestEntityTooLarge, true
	case errors.Is(err, tableimport.ErrSheetDownload):
		return http.StatusServiceUnavailable, true
	case errors.As(err, &reqErr), errors.Is(err, tableimport.ErrNotASheetsURL):
		return http.StatusBadRequest, true
	case errors.Is(err, tableimport.ErrFileTooLarge), errors.Is(err, tableimport.ErrTooManyRows), errors.Is(err, tableimport.ErrRecordTooLarge):
		return http.StatusRequestEntityTooLarge, true
	case errors.Is(err, tableimport.ErrUnsupportedFormat), errors.Is(err, tableimport.ErrActiveContent), errors.Is(err, tableimport.ErrZipBomb):
		return http.StatusUnsupportedMediaType, true
	case errors.Is(err, tableimport.ErrTableExists):
		return http.StatusConflict, true
	case errors.Is(err, projectdb.ErrNotServable), errors.Is(err, domain.ErrNoDatabase):
		return http.StatusConflict, true
	case errors.Is(err, tableimport.ErrDiskFull):
		return http.StatusInsufficientStorage, true
	case errors.Is(err, errSheetsUnavailable):
		return http.StatusServiceUnavailable, true
	case errors.As(err, &fileErr), errors.As(err, &rowErrs), errors.Is(err, tableimport.ErrEmptyFile),
		errors.Is(err, tableimport.ErrTableMissing), errors.Is(err, tableimport.ErrColumnsMissing),
		errors.Is(err, tableimport.ErrTimedOut), errors.Is(err, tableimport.ErrSheetNotPublic), errors.Is(err, tableimport.ErrNotUTF8):
		return http.StatusUnprocessableEntity, true
	}
	return http.StatusInternalServerError, false
}

func importErrorMessage(err error) string {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return tableimport.ErrFileTooLarge.Error()
	}
	if errors.Is(err, tableimport.ErrSheetDownload) {
		return tableimport.ErrSheetDownload.Error()
	}
	if _, known := importStatus(err); known {
		return err.Error()
	}
	return "the import failed"
}

func writeImportError(w http.ResponseWriter, err error) {
	status, known := importStatus(err)
	if !known {
		log.Printf("ERROR: table import: %v", err)
	}
	if status == http.StatusServiceUnavailable {
		status = outsideFailed(w)
	}
	body := map[string]any{"error": importErrorMessage(err), "status": status}
	var rowErrs *tableimport.RowErrors
	if errors.As(err, &rowErrs) {
		body["rowErrors"] = rowErrs.Errors
	}
	// The caller's own rows are answered in the database's words; the log and the record never are.
	if message, rows, ok := tableimport.DatabaseWords(err); ok {
		body["error"] = message
		if rows != nil {
			body["rowErrors"] = rows
		}
	}
	writeJSONStatus(w, status, body)
}
