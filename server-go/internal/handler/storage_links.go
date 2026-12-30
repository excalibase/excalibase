package handler

import (
	"context"
	"errors"
	"io"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/overbreak"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	"github.com/go-chi/chi/v5"
)

// Links on our own host (EXC-1076). The routes below are what every upload,
// download and public link of a bucket points at. Bytes pass through this
// process: it reads the object store with its own credentials and answers with
// the object's headers and body, so no browser, SDK or customer function ever
// learns the store's address, the platform bucket or the internal bucket id.
//
// A private link carries its own short-lived token (exp, sig; see
// storagesvc.LinkSigner). The token is the credential, not a cookie, so these
// routes answer any origin and never set Allow-Credentials.

const (
	linkSignRoute     = "/storage/v1/object/sign/{projectId}/{bucket}/*"
	linkUploadRoute   = "/storage/v1/object/upload/{projectId}/{bucket}/{uploadId}"
	linkBucketParam   = "bucket"
	hdrAllowOrigin    = "Access-Control-Allow-Origin"
	hdrAllowMethods   = "Access-Control-Allow-Methods"
	hdrAllowHeaders   = "Access-Control-Allow-Headers"
	hdrMaxAge         = "Access-Control-Max-Age"
	hdrDisposition    = "Content-Disposition"
	hdrContentLength  = "Content-Length"
	errLinkNotFound   = "not found"
	headerRange       = "Range"
	headerNoSniff     = "X-Content-Type-Options"
	linkCORSMethods   = "GET, HEAD, PUT, OPTIONS"
	linkCORSHeaders   = "Content-Type, Content-Length, Range, If-None-Match"
	linkCORSExpose    = "Content-Length, Content-Range, Content-Type, ETag, Accept-Ranges"
	linkReadStall     = time.Minute
	publicMaxAgeValue = "public, max-age=60"
)

// singleRange is the one Range form passed to the store; anything else is
// answered with the whole object, which RFC 9110 allows for a range it ignores.
var singleRange = regexp.MustCompile(`^bytes=\d*-\d*$`)

// LinkRoutes mounts the token routes. Mount with the public routes: they sit
// outside the project-access gate and carry their own credential. servable is
// the check that the project may be served, answering with RefuseLink.
//
// Whatever is wrong with the request's own shape is said first, and a preflight
// looks nothing up, so neither tells whether the project exists (EXC-1209).
func (h *StorageHandler) LinkRoutes(r chi.Router, servable ...func(http.Handler) http.Handler) {
	r.Options(linkSignRoute, h.linkPreflight)
	read := r.With(servable...)
	read.Get(linkSignRoute, h.SignedGetObject)
	read.Head(linkSignRoute, h.SignedGetObject)
	r.Options(linkUploadRoute, h.linkPreflight)
	r.With(append([]func(http.Handler) http.Handler{checkUploadShape}, servable...)...).Put(linkUploadRoute, h.ReceiveUpload)
}

// RefuseLink is the one answer of a link that gives nothing: no project, bucket
// or file, a private bucket, a bad or expired signature.
func RefuseLink(w http.ResponseWriter, _ *http.Request) {
	linkCORS(w)
	httpError(w, errLinkNotFound, http.StatusNotFound)
}

// checkUploadShape refuses an upload whose request does not match what its link
// names, before anything about the project is read.
func checkUploadShape(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		size, err := strconv.ParseInt(q.Get("size"), 10, 64)
		switch {
		case err != nil || size <= 0:
			RefuseLink(w, r)
		case !strings.EqualFold(strings.TrimSpace(r.Header.Get(hdrContentType)), q.Get("type")):
			linkCORS(w)
			httpError(w, "Content-Type must be exactly what the upload link was made for", http.StatusBadRequest)
		case r.ContentLength != size:
			linkCORS(w)
			httpError(w, "Content-Length must be exactly what the upload link was made for", http.StatusBadRequest)
		default:
			next.ServeHTTP(w, r)
		}
	})
}

func linkCORS(w http.ResponseWriter) {
	w.Header().Set(hdrAllowOrigin, "*")
	w.Header().Set("Access-Control-Expose-Headers", linkCORSExpose)
}

func (h *StorageHandler) linkPreflight(w http.ResponseWriter, _ *http.Request) {
	linkCORS(w)
	w.Header().Set(hdrAllowMethods, linkCORSMethods)
	w.Header().Set(hdrAllowHeaders, linkCORSHeaders)
	w.Header().Set(hdrMaxAge, "3600")
	w.WriteHeader(http.StatusNoContent)
}

// linkKey is the object key of a wildcard route, decoded exactly once.
func linkKey(r *http.Request) (string, bool) { return publicOriginKey(r) }

func readRequest(r *http.Request) storagesvc.ReadRequest {
	rr := storagesvc.ReadRequest{HeadOnly: r.Method == http.MethodHead}
	if v := r.Header.Get(headerRange); singleRange.MatchString(v) {
		rr.Range = v
	}
	return rr
}

// SignedGetObject serves a private object for a download link.
func (h *StorageHandler) SignedGetObject(w http.ResponseWriter, r *http.Request) {
	linkCORS(w)
	key, ok := linkKey(r)
	if !ok {
		httpError(w, errLinkNotFound, http.StatusNotFound)
		return
	}
	q := r.URL.Query()
	headers := objectHeaders{Download: q.Get("d") == "1", CacheControl: "private, no-store"}
	h.serveLinked(w, r, "signed read", headers, func(ctx context.Context) (*storagesvc.StreamedObject, error) {
		return h.svc.OpenSigned(ctx, chi.URLParam(r, projectParam), chi.URLParam(r, linkBucketParam), key,
			storagesvc.SignedRead{Exp: q.Get("exp"), Sig: q.Get("sig"), Download: q.Get("d") == "1"}, readRequest(r))
	})
}

// PublicGetObject serves an object of a public bucket (no token).
func (h *StorageHandler) PublicGetObject(w http.ResponseWriter, r *http.Request) {
	linkCORS(w)
	key, ok := linkKey(r)
	if !ok {
		httpError(w, errLinkNotFound, http.StatusNotFound)
		return
	}
	h.serveLinked(w, r, "public read", objectHeaders{CacheControl: publicMaxAgeValue}, func(ctx context.Context) (*storagesvc.StreamedObject, error) {
		return h.svc.OpenPublic(ctx, chi.URLParam(r, projectParam), chi.URLParam(r, linkBucketParam), key, readRequest(r))
	})
}

// PublicOriginGetObject serves the older public links (the store key layout)
// from the same bytes; see Service.OpenPublicOrigin.
func (h *StorageHandler) PublicOriginGetObject(w http.ResponseWriter, r *http.Request) {
	linkCORS(w)
	key, ok := linkKey(r)
	if !ok {
		httpError(w, errLinkNotFound, http.StatusNotFound)
		return
	}
	h.serveLinked(w, r, "public origin read", objectHeaders{CacheControl: publicMaxAgeValue}, func(ctx context.Context) (*storagesvc.StreamedObject, error) {
		return h.svc.OpenPublicOrigin(ctx, chi.URLParam(r, projectParam), chi.URLParam(r, "bucketId"), key, readRequest(r))
	})
}

// serveLinked opens a link's object and streams it, under the stall guards.
func (h *StorageHandler) serveLinked(w http.ResponseWriter, r *http.Request, op string, headers objectHeaders, open objectOpen) {
	stall := stallOr(h.downloadStall)
	obj, release, err := openStalled(r.Context(), stall, open)
	if err != nil {
		linkReadError(w, op, err)
		return
	}
	defer release()
	writeStalled(w, r, stall, obj, headers)
}

// linkReadError answers a read that did not open. A missing object, a bad or
// expired token and a private bucket are the same 404.
func linkReadError(w http.ResponseWriter, op string, err error) {
	if errors.Is(err, storagesvc.ErrRangeNotSatisfiable) {
		httpError(w, "range not satisfiable", http.StatusRequestedRangeNotSatisfiable)
		return
	}
	if errors.Is(err, storagesvc.ErrObjectNotFound) || errors.Is(err, storagesvc.ErrBucketNotFound) || errors.Is(err, storagesvc.ErrLinkInvalid) {
		httpError(w, errLinkNotFound, http.StatusNotFound)
		return
	}
	storageError(w, op, err)
}

type objectHeaders struct {
	Download     bool
	CacheControl string
	// Filename names the saved file of a download; empty leaves the name to the link's path.
	Filename string
}

// writeObject answers with the object's own headers and streams its body. An
// object the browser would run is served as an inert download, and nothing is
// ever sniffed or framed.
func writeObject(w http.ResponseWriter, r *http.Request, obj *storagesvc.StreamedObject, oh objectHeaders) {
	if obj.Body != nil {
		defer obj.Body.Close()
	}
	h := w.Header()
	contentType := obj.ContentType
	if contentType == "" || oh.Download {
		contentType = "application/octet-stream"
	}
	h.Set(hdrContentType, contentType)
	if oh.Download {
		disposition := "attachment"
		if oh.Filename != "" {
			disposition += `; filename="` + oh.Filename + `"`
		}
		h.Set(hdrDisposition, disposition)
	}
	h.Set("Accept-Ranges", "bytes")
	h.Set(cacheControlHeader, oh.CacheControl)
	h.Set(headerNoSniff, "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	if obj.ETag != "" {
		h.Set("ETag", `"`+obj.ETag+`"`)
	}
	if !obj.LastModified.IsZero() {
		h.Set("Last-Modified", obj.LastModified.UTC().Format(http.TimeFormat))
	}
	if obj.ContentRange != "" {
		h.Set("Content-Range", obj.ContentRange)
	}
	h.Set(hdrContentLength, strconv.FormatInt(obj.ContentLength, 10))
	if !obj.Partial && obj.ETag != "" && r.Header.Get(headerRange) == "" && strings.Contains(r.Header.Get("If-None-Match"), `"`+obj.ETag+`"`) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	status := http.StatusOK
	if obj.Partial {
		status = http.StatusPartialContent
	}
	w.WriteHeader(status)
	if r.Method == http.MethodHead || obj.Body == nil {
		return
	}
	if _, err := io.Copy(w, obj.Body); err != nil {
		log.Printf("storage link read: copy: %v", err)
	}
}

// ReceiveUpload takes the one body an upload link was made for and streams it
// to the store. The link pins the declared type and length; a body that is not
// exactly that is refused before it is read.
func (h *StorageHandler) ReceiveUpload(w http.ResponseWriter, r *http.Request) {
	linkCORS(w)
	q := r.URL.Query()
	// checkUploadShape has already refused a size that does not parse.
	size, err := strconv.ParseInt(q.Get("size"), 10, 64)
	if err != nil {
		RefuseLink(w, r)
		return
	}
	mimeType := q.Get("type")
	body := &stallReader{r: r.Body, control: http.NewResponseController(w), stall: linkReadStall}
	err = h.svc.ReceiveUpload(r.Context(), chi.URLParam(r, projectParam), chi.URLParam(r, linkBucketParam), storagesvc.UploadLinkBody{
		UploadID: chi.URLParam(r, "uploadId"), MimeType: mimeType, Size: size, Exp: q.Get("exp"), Sig: q.Get("sig"), Body: body,
	})
	switch {
	case err == nil:
		w.WriteHeader(http.StatusOK)
	case errors.Is(err, storagesvc.ErrUploadBusy):
		overbreak.NothingRan(w)
		w.Header().Set(headerRetryAfter, "5")
		httpError(w, storagesvc.ErrUploadBusy.Error(), http.StatusServiceUnavailable)
	case errors.Is(err, storagesvc.ErrObjectNotFound):
		httpError(w, errLinkNotFound, http.StatusNotFound)
	case errors.Is(err, storagesvc.ErrBucketUnread):
		overbreak.NothingRan(w)
		writeNotJudged(w, err)
	default:
		storageError(w, "receive upload", err)
	}
}

// stallReader gives a client linkReadStall to send each next piece of the body,
// however long the whole upload takes: a slow connection may finish, one that
// stops is cut.
type stallReader struct {
	r       io.Reader
	control *http.ResponseController
	stall   time.Duration
}

func (s *stallReader) Read(p []byte) (int, error) {
	_ = s.control.SetReadDeadline(time.Now().Add(s.stall))
	return s.r.Read(p)
}
