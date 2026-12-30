package handler

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/overbreak"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	"github.com/go-chi/chi/v5"
	tusd "github.com/tus/tusd/v2/pkg/handler"
)

// Resumable/multipart uploads via tusd (https://tus.io), backed by an S3Store
// pointing at R2. Large files upload reliably — resumable, parallel, ~5 TiB
// ceiling — while the presigned single-PUT flow stays intact for small files.
//
// The tus surface lives under the existing project-scoped storage mount
// (POST/PATCH/HEAD/DELETE /api/projects/{projectId}/storage/tus...), behind the
// same auth + RequireProjectAccess middleware as every other storage route.
// Two callbacks tie tus into the existing bucket/object model:
//
//   - prepareTusUpload (pre-create) validates the target bucket the same way
//     SignUploadURL does and pins the S3 object key to the canonical layout,
//     so a resumed upload lands exactly where a presigned one would.
//   - recordTusUpload (pre-finish) records the object metadata in pg_storage
//     the same way ConfirmUpload does, so tus objects appear in list/download.

// tusUploadIDKey carries the staged upload's id from the create callback to
// the completion callback through the upload's own metadata.
const tusUploadIDKey = "excalibaseUploadId"

// tusUploadErrCode is the code of every refusal of an upload that is not about its metadata.
const tusUploadErrCode = "ERR_TUS_UPLOAD"

// tusMetadataErrCode is the code of every refusal about an upload's metadata.
const tusMetadataErrCode = "ERR_TUS_METADATA"

type tusCtxKey string

// tusProjectCtxKey carries the path-derived projectId into the tusd callbacks,
// which run without the chi routing context.
const tusProjectCtxKey tusCtxKey = "tusProjectID"

// EnableResumableUploads builds the tusd handler over the given store composer
// and wires the create/finish callbacks. Call once at startup before Routes()
// is mounted. A nil composer (R2 not configured) leaves the feature disabled;
// the /tus routes are then never registered.
func (h *StorageHandler) EnableResumableUploads(composer *tusd.StoreComposer) error {
	if composer == nil {
		return nil
	}
	th, err := tusd.NewHandler(tusd.Config{
		// The real project prefix lives in the chi mount path; serveTus strips
		// it before delegating and re-injects it into the Location header.
		BasePath:                  "/",
		StoreComposer:             composer,
		PreUploadCreateCallback:   h.prepareTusUpload,
		PreFinishResponseCallback: h.recordTusUpload,
	})
	if err != nil {
		return fmt.Errorf("tusd handler: %w", err)
	}
	h.tusd, h.tusStore = th, composer
	return nil
}

// tusScope is who a resumable request acts for. Studio's route (a project
// member through /api) has the project only; the app route (EXC-1076) also has
// the caller and the route's bucket, which the callbacks hold the upload to.
type tusScope struct {
	projectID string
	aad       string // what sealed ids are bound to
	mount     string // the path the client reaches the route on
	origin    string // set: Location names this origin, not the request's
	user      *storagesvc.EndUser
	bucket    *storagesvc.Bucket
}

const tusScopeCtxKey tusCtxKey = "tusScope"

// tusMaxPartBytes bounds one PATCH, the size of a part a client sends. It is
// the edge's own limit for any other request.
const tusMaxPartBytes = middleware.TusPartBodyLimit

// tusAAD is what an app caller's upload ids are bound to: the project, the bucket
// and the user, so another user or another bucket cannot open them.
func tusAAD(projectID, bucketName, subject string) string {
	return projectID + "\x00" + bucketName + "\x00" + subject
}

// serveTus adapts the project-scoped chi route to tusd's routed handler, which
// assumes it owns its base path. It strips the dynamic mount prefix
// (/api/projects/{projectId}/storage/tus) so tusd sees only the upload id,
// stashes the projectId for the callbacks, and rewrites the Location header so
// the client's follow-up PATCH/HEAD routes back through the same middleware.
func (h *StorageHandler) serveTus(w http.ResponseWriter, r *http.Request) {
	projectID := chi.URLParam(r, "projectId")
	uploadID := chi.URLParam(r, "*")                                              // "" for POST to the collection root
	mountPath := strings.TrimRight(strings.TrimSuffix(r.URL.Path, uploadID), "/") // .../storage/tus
	h.serveTusScoped(w, r, tusScope{projectID: projectID, aad: projectID, mount: mountPath}, uploadID)
}

// ServeAppTus is the resumable route for a project's apps and SDK, after the
// caller was verified and the bucket resolved.
func (h *StorageHandler) ServeAppTus(w http.ResponseWriter, r *http.Request, user storagesvc.EndUser, bucket *storagesvc.Bucket) {
	projectID := chi.URLParam(r, "projectId")
	links := h.svc.Links()
	origin := ""
	if links != nil {
		origin = links.Origin()
	}
	mount := "/storage/v1/" + projectID + "/buckets/" + chi.URLParam(r, linkBucketParam) + "/tus"
	h.serveTusScoped(w, r, tusScope{
		projectID: projectID, aad: tusAAD(projectID, bucket.Name, user.Subject), mount: mount, origin: origin, user: &user, bucket: bucket,
	}, strings.TrimPrefix(chi.URLParam(r, "*"), "/"))
}

func (h *StorageHandler) serveTusScoped(w http.ResponseWriter, r *http.Request, scope tusScope, uploadID string) {
	links := h.svc.Links()
	if links == nil {
		httpError(w, errStorageFailed, http.StatusInternalServerError)
		return
	}
	// The id a client holds is sealed: the store's own id is the key of the
	// bytes, and names the platform bucket and the internal bucket id (EXC-1076).
	storeID, err := openTusID(links, scope.aad, uploadID)
	if err != nil {
		httpError(w, errObjectNotFound, http.StatusNotFound)
		return
	}
	ctx := context.WithValue(context.WithValue(r.Context(), tusProjectCtxKey, scope.projectID), tusScopeCtxKey, &scope)
	if r.Method == http.MethodPatch {
		// A part streams through this process like a single PUT does, so it takes
		// one of the same slots, is bounded, and has a minute to send each next piece.
		release, err := h.svc.TryAcquireUploadSlot()
		if err != nil {
			overbreak.NothingRan(w)
			w.Header().Set(headerRetryAfter, "5")
			httpError(w, storagesvc.ErrUploadBusy.Error(), http.StatusServiceUnavailable)
			return
		}
		defer release()
		r.Body = &stallBody{ReadCloser: http.MaxBytesReader(w, r.Body, tusMaxPartBytes), control: http.NewResponseController(w), stall: linkReadStall}
	}
	if storeID != "" && (r.Method == http.MethodPatch || r.Method == http.MethodHead) {
		if err := h.settleTus(ctx, storeID); err != nil {
			writeTusRefusal(w, err)
			return
		}
	}
	rr := r.Clone(ctx)
	rr.URL.Path = "/" + storeID

	h.tusd.ServeHTTP(&tusLocationRewriter{ResponseWriter: w, mountPath: scope.mount, origin: scope.origin, seal: func(id string) string { return links.SealID(scope.aad, id) }}, rr)
}

// stallBody gives a client linkReadStall to send each next piece of a body.
type stallBody struct {
	io.ReadCloser
	control *http.ResponseController
	stall   time.Duration
}

func (b *stallBody) Read(p []byte) (int, error) {
	_ = b.control.SetReadDeadline(time.Now().Add(b.stall))
	return b.ReadCloser.Read(p)
}

// appScope is the caller and bucket an app route holds an upload to, nil on Studio's route.
func appScope(ctx context.Context) *tusScope {
	if scope, _ := ctx.Value(tusScopeCtxKey).(*tusScope); scope != nil && scope.bucket != nil {
		return scope
	}
	return nil
}

// appTarget settles the bucket and the right to write the key for an app caller:
// the bucket is the route's, whatever the metadata says, and the bucket's rule
// for the caller's role applies to the key. It is checked at create and again
// at finish.
func appTarget(ctx context.Context, bucket, key string) (string, error) {
	scope := appScope(ctx)
	if scope == nil {
		return bucket, nil
	}
	if bucket != "" && bucket != scope.bucket.Name {
		return "", tusd.NewError(tusMetadataErrCode, "the upload names another bucket than the route's", http.StatusBadRequest)
	}
	if !scope.bucket.Allows(*scope.user, storagesvc.OpWrite, key) {
		return "", tusd.NewError("ERR_TUS_FORBIDDEN", errStorageNotAllowed, http.StatusForbidden)
	}
	return scope.bucket.Name, nil
}

// openTusID is the store's id for the sealed one a client sent; the collection
// root (no id) is "". An id of another project, a damaged one and a raw store
// key all fail the same way.
func openTusID(links *storagesvc.LinkSigner, projectID, sealed string) (string, error) {
	if sealed == "" {
		return "", nil
	}
	return links.OpenID(projectID, sealed)
}

// prepareTusUpload (tusd PreUploadCreateCallback) validates the target bucket
// and pins the S3 object key to the canonical projects/{projectId}/buckets/
// {bucket}/{key} layout so the upload is downloadable through the existing
// signed-URL path.
func (h *StorageHandler) prepareTusUpload(event tusd.HookEvent) (tusd.HTTPResponse, tusd.FileInfoChanges, error) {
	ctx := event.Context
	projectID, _ := ctx.Value(tusProjectCtxKey).(string)
	bucket, key := tusBucketAndKey(event.Upload.MetaData)
	if key != "" {
		var err error
		if bucket, err = appTarget(ctx, bucket, key); err != nil {
			return tusd.HTTPResponse{}, tusd.FileInfoChanges{}, err
		}
	}
	if projectID == "" || bucket == "" || key == "" {
		return tusd.HTTPResponse{}, tusd.FileInfoChanges{},
			tusd.NewError(tusMetadataErrCode, "resumable upload requires 'bucket' and 'key' (or 'filename') metadata", http.StatusBadRequest)
	}
	tier, err := h.tierFor(projectID)
	if err != nil {
		return tusd.HTTPResponse{}, tusd.FileInfoChanges{},
			tusd.NewError("ERR_TUS_TIER", errStorageFailed, http.StatusInternalServerError)
	}
	storeKey, uploadID, err := h.svc.StartResumableUpload(ctx, projectID, bucket, tier, storagesvc.UploadURLRequest{
		Key:      key,
		MimeType: event.Upload.MetaData["filetype"],
		Size:     event.Upload.Size,
	})
	if err != nil {
		return tusd.HTTPResponse{}, tusd.FileInfoChanges{}, tusError(err)
	}
	// The upload id travels in the tus metadata, which is the only state that
	// survives from creation to completion; the completion callback confirms
	// with it, exactly as a presigned client would.
	metadata := tusd.MetaData{}
	for k, v := range event.Upload.MetaData {
		metadata[k] = v
	}
	storagesvc.ForgetRecordedMark(metadata)
	metadata[tusUploadIDKey] = uploadID
	metadata["bucket"] = bucket
	// Setting ID makes the S3 object key equal storeKey (ObjectPrefix is empty).
	return tusd.HTTPResponse{}, tusd.FileInfoChanges{ID: storeKey, MetaData: metadata}, nil
}

// recordTusUpload (tusd PreFinishResponseCallback) records the completed
// object's metadata in pg_storage, the same way ConfirmUpload does, before the
// client is told the upload succeeded. Runs synchronously so a metadata write
// failure surfaces to the client instead of silently orphaning the object.
func (h *StorageHandler) recordTusUpload(event tusd.HookEvent) (tusd.HTTPResponse, error) {
	ctx := event.Context
	projectID, _ := ctx.Value(tusProjectCtxKey).(string)
	bucket, key := tusBucketAndKey(event.Upload.MetaData)
	if key != "" {
		var err error
		if bucket, err = appTarget(ctx, bucket, key); err != nil {
			return tusd.HTTPResponse{}, err
		}
	}
	if projectID == "" || bucket == "" || key == "" {
		return tusd.HTTPResponse{}, tusd.NewError(tusMetadataErrCode, "missing tus metadata on completion", http.StatusBadRequest)
	}
	ownerID := ""
	if user := auth.GetUser(ctx); user != nil {
		ownerID = user.ID
	}
	if scope := appScope(ctx); scope != nil {
		ownerID = endUserOwnerPrefix + scope.user.Subject
	}
	// Size and type come back from the object store, not from the tus
	// metadata, so a resumable upload is held to the same limits as a
	// presigned one.
	tier, err := h.tierFor(projectID)
	if err != nil {
		return tusd.HTTPResponse{}, tusd.NewError("ERR_TUS_TIER", errStorageFailed, http.StatusInternalServerError)
	}
	if _, err := h.svc.ConfirmResumableUpload(ctx, projectID, bucket, tier, ownerID, storagesvc.ConfirmUploadRequest{
		Key:      key,
		UploadID: event.Upload.MetaData[tusUploadIDKey],
	}, h.noteTusRecorded(event.Upload.ID)); err != nil {
		return tusd.HTTPResponse{}, h.tusConfirmRefusal(ctx, event.Upload.ID, err)
	}
	return tusd.HTTPResponse{}, nil
}

// tusError maps a storage failure onto what a resumable-upload client may read:
// the sentences written for the caller, and one fixed sentence for the rest, so
// no store address or key reaches the answer (EXC-1076).
func tusError(err error) error {
	var invalid *storagesvc.ValidationError
	switch {
	case errors.Is(err, storagesvc.ErrBucketNotFound), errors.Is(err, storagesvc.ErrObjectNotFound):
		return tusd.NewError(tusUploadErrCode, err.Error(), http.StatusNotFound)
	case errors.Is(err, storagesvc.ErrBucketDeleting):
		return tusd.NewError(tusUploadErrCode, err.Error(), http.StatusConflict)
	case errors.As(err, &invalid):
		return tusd.NewError(tusUploadErrCode, invalid.Error(), http.StatusBadRequest)
	}
	log.Printf("storage resumable upload: %v", err)
	return tusd.NewError(tusUploadErrCode, errStorageFailed, http.StatusInternalServerError)
}

// tusBucketAndKey pulls the target bucket + object key from tus upload
// metadata. 'key' is preferred; 'filename' (the tus-js-client default) is the
// fallback so browser clients work without extra configuration.
func tusBucketAndKey(md tusd.MetaData) (bucket, key string) {
	bucket = md["bucket"]
	key = md["key"]
	if key == "" {
		key = md["filename"]
	}
	return bucket, key
}

// tusLocationRewriter re-inserts the stripped mount path into the Location
// header tusd emits on upload creation, so the client's follow-up requests hit
// the project-scoped route again, and swaps the store's upload id in it for the
// sealed one. A failure answer (5xx) carries one fixed sentence instead of
// tusd's own text, which for a store fault is the store's error. Unwrap is
// preserved so tusd's read/write deadline control (net/http.ResponseController)
// keeps working through the wrap.
type tusLocationRewriter struct {
	http.ResponseWriter
	mountPath string
	origin    string
	seal      func(id string) string
	rewritten bool
	failed    bool
	wrote     bool
}

func (w *tusLocationRewriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *tusLocationRewriter) WriteHeader(statusCode int) {
	if !w.rewritten {
		w.rewritten = true
		if loc := w.Header().Get("Location"); loc != "" {
			w.Header().Set("Location", injectMountPath(loc, w.mountPath, w.origin, w.seal))
		}
	}
	if statusCode >= http.StatusInternalServerError {
		w.failed = true
		w.Header().Set(hdrContentType, "text/plain; charset=utf-8")
		w.Header().Set(hdrContentLength, strconv.Itoa(len(errStorageFailed)))
	}
	w.ResponseWriter.WriteHeader(statusCode)
}

func (w *tusLocationRewriter) Write(p []byte) (int, error) {
	if !w.failed {
		return w.ResponseWriter.Write(p)
	}
	if !w.wrote {
		w.wrote = true
		if _, err := w.ResponseWriter.Write([]byte(errStorageFailed)); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// injectMountPath prefixes the path of a tusd-generated absolute Location URL
// with the storage mount path and seals the id after it. tusd emits
// proto://host/{id} (BasePath "/"); the result is proto://host{mountPath}/{sealed id}.
func injectMountPath(location, mountPath, origin string, seal func(id string) string) string {
	u, err := url.Parse(location)
	if err != nil {
		return location
	}
	u.RawPath = ""
	if base, err := url.Parse(origin); err == nil && origin != "" {
		u.Scheme, u.Host = base.Scheme, base.Host
	}
	u.Path = mountPath + "/" + seal(strings.TrimPrefix(u.Path, "/"))
	return u.String()
}
