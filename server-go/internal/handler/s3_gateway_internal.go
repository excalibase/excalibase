package handler

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/excalibase/provisioning-poc/internal/auth"
	"github.com/excalibase/provisioning-poc/internal/middleware"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/s3op"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/sigv4"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/wire"
	"github.com/excalibase/provisioning-poc/internal/s3keys"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	"github.com/go-chi/chi/v5"
)

const (
	maxGatewayBodyBytes = 64 << 10
	queryPrefix         = "prefix"
)

type gatewayKeys interface {
	Authenticate(ctx context.Context, check sigv4.Check) (*s3keys.Key, []byte, error)
	Access(ctx context.Context, accessKeyID, bucket string, op s3keys.Operation) (*s3keys.Key, []byte, error)
}

type gatewayStorage interface {
	ListBuckets(ctx context.Context, projectID string) ([]storagesvc.Bucket, error)
	S3List(ctx context.Context, projectID, bucket string, req storagesvc.S3ListRequest) (*storagesvc.S3ListResult, error)
	S3Stat(ctx context.Context, projectID, bucket, key string) (*storagesvc.Object, error)
	S3ReadURL(ctx context.Context, projectID, bucket, key string) (string, *storagesvc.Object, error)
}

// S3GatewayHandler serves the S3 gateway's calls (EXC-630, ADR 0044). The
// gateway has no database, vault or store credentials; each call names an
// access key, and the project is always that key's own, so nothing the
// gateway sends can reach another project.
type S3GatewayHandler struct {
	keys    gatewayKeys
	storage gatewayStorage
	writer  gatewayWriter
	// multipart is nil when the storage cannot run multipart uploads.
	multipart gatewayMultipart
	tiers     func(projectID string) (string, error)
	now       func() time.Time
}

func NewS3GatewayHandler(keys gatewayKeys, storage gatewayStorage) *S3GatewayHandler {
	writer, _ := storage.(gatewayWriter)
	multipart, _ := storage.(gatewayMultipart)
	return &S3GatewayHandler{keys: keys, storage: storage, writer: writer, multipart: multipart, now: time.Now}
}

// WithTiers says how to find the plan a project's quota is measured against.
func (h *S3GatewayHandler) WithTiers(tiers func(projectID string) (string, error)) *S3GatewayHandler {
	h.tiers = tiers
	return h
}

// Routes mounts the calls; the caller admits only the gateway's service token.
func (h *S3GatewayHandler) Routes(r chi.Router) {
	r.Post(wire.Path+wire.Authorize, h.authorize)
	r.Post(wire.Path+wire.Buckets, h.buckets)
	r.Post(wire.Path+wire.Bucket, h.bucket)
	r.Post(wire.Path+wire.Objects, h.objects)
	r.Post(wire.Path+wire.Object, h.object)
	r.Post(wire.Path+wire.Put, h.putBegin)
	r.Post(wire.Path+wire.PutDone, h.putDone)
	r.Post(wire.Path+wire.Delete, h.deleteOne)
	r.Post(wire.Path+wire.DeleteMany, h.deleteMany)
	r.Post(wire.Path+wire.MultipartCreate, h.multipartCreate)
	r.Post(wire.Path+wire.MultipartPart, h.multipartPart)
	r.Post(wire.Path+wire.MultipartComplete, h.multipartComplete)
	r.Post(wire.Path+wire.MultipartAbort, h.multipartAbort)
	r.Post(wire.Path+wire.MultipartParts, h.multipartParts)
}

// S3GatewayGate admits a service token holding the gateway's capability.
func S3GatewayGate() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return auth.RequireAuth(middleware.RequireCapability(middleware.S3GatewayCapability())(next))
	}
}

func decodeGateway(w http.ResponseWriter, r *http.Request, into any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxGatewayBodyBytes))
	if err := decoder.Decode(into); err != nil {
		writeGatewayError(w, &sigv4.Error{Status: http.StatusBadRequest, Code: "InvalidRequest", Message: "the call is not valid"})
		return false
	}
	return true
}

func writeGatewayError(w http.ResponseWriter, err error) {
	var s3err *sigv4.Error
	switch {
	case errors.As(err, &s3err):
	case errors.Is(err, s3keys.ErrUnknownKey):
		s3err = sigv4.ErrDenied
	case errors.Is(err, s3keys.ErrNotPermitted):
		s3err = &sigv4.Error{Status: http.StatusForbidden, Code: "AccessDenied", Message: "the access key may not do this"}
	case errors.Is(err, s3keys.ErrProjectNotServing):
		// 403, not 503: clients retry a 503, and a deleted project does not come back by itself.
		s3err = &sigv4.Error{Status: http.StatusForbidden, Code: "AccessDenied", Message: "the project is not available"}
	case errors.Is(err, wire.ErrMetadataTooLarge):
		s3err = &sigv4.Error{Status: http.StatusBadRequest, Code: "MetadataTooLarge", Message: "your metadata headers exceed the maximum allowed metadata size"}
	case errors.Is(err, storagesvc.ErrBucketNotFound):
		s3err = &sigv4.Error{Status: http.StatusNotFound, Code: "NoSuchBucket", Message: "the specified bucket does not exist"}
	case errors.Is(err, storagesvc.ErrEntityTooLarge):
		s3err = &sigv4.Error{Status: http.StatusBadRequest, Code: "EntityTooLarge", Message: "the object is larger than this bucket accepts"}
	case errors.Is(err, storagesvc.ErrNoSuchUpload):
		s3err = &sigv4.Error{Status: http.StatusNotFound, Code: "NoSuchUpload", Message: "the specified upload does not exist"}
	case errors.Is(err, storagesvc.ErrTooManyPartLinks):
		s3err = &sigv4.Error{Status: http.StatusServiceUnavailable, Code: "SlowDown", Message: "too many part uploads are in flight; retry shortly"}
	case errors.Is(err, storagesvc.ErrObjectNotFound):
		s3err = &sigv4.Error{Status: http.StatusNotFound, Code: "NoSuchKey", Message: "the specified key does not exist"}
	default:
		s3err = gatewayFault(err)
	}
	writeJSONStatus(w, s3err.Status, wire.ErrorBody{Code: s3err.Code, Message: s3err.Message, Status: s3err.Status})
}

func gatewayFault(err error) *sigv4.Error {
	var invalid *storagesvc.ValidationError
	if errors.As(err, &invalid) {
		return &sigv4.Error{Status: http.StatusBadRequest, Code: "InvalidArgument", Message: invalid.Msg}
	}
	log.Printf("s3 gateway call failed: %v", err)
	return &sigv4.Error{Status: http.StatusServiceUnavailable, Code: "ServiceUnavailable", Message: "please retry the request later"}
}

func (h *S3GatewayHandler) authorize(w http.ResponseWriter, r *http.Request) {
	var check sigv4.Check
	if !decodeGateway(w, r, &check) {
		return
	}
	key, grantKey, err := h.keys.Authenticate(r.Context(), check)
	if err != nil {
		writeGatewayError(w, err)
		return
	}
	method, path, query, err := check.Request()
	if err != nil {
		writeGatewayError(w, err)
		return
	}
	request, err := s3op.Parse(method, path, query)
	if err != nil {
		writeGatewayError(w, err)
		return
	}
	if !key.Permits(request.Bucket, keyOperation(request.Op)) {
		writeGatewayError(w, s3keys.ErrNotPermitted)
		return
	}
	claims := wire.GrantClaims{
		KeyID: check.AccessKeyID, Op: request.Kind.Name(), Bucket: request.Bucket,
		Subject: grantSubject(request, query), Expires: h.now().Add(wire.GrantTTL).Unix(),
	}
	writeJSON(w, wire.AuthorizeResponse{Grant: wire.SealGrant(grantKey, claims)})
}

// grantSubject is the part of a call a grant pins beyond its bucket: the
// object's key, or the prefix of a listing.
func grantSubject(request s3op.Request, query url.Values) string {
	if request.Kind == s3op.ListObjects {
		return query.Get(queryPrefix)
	}
	return request.Key
}

// admit checks the call's grant against the call's own arguments, under the
// key the control plane resolves afresh. Anything short of a grant it sealed
// for exactly this call is the same denial as a bad signature, so a service
// token alone, or a guessed key id, learns nothing.
func (h *S3GatewayHandler) admit(ctx context.Context, want wire.GrantClaims, grant string, ops ...string) (*s3keys.Key, error) {
	key, _, err := h.admitFor(ctx, s3keys.OpRead, want, grant, ops...)
	return key, err
}

// admitFor is admit for a call that needs the key to hold op, and also hands
// back the key's grant key, for the calls that seal a ticket of their own.
func (h *S3GatewayHandler) admitFor(ctx context.Context, op s3keys.Operation, want wire.GrantClaims, grant string, ops ...string) (*s3keys.Key, []byte, error) {
	key, grantKey, err := h.keys.Access(ctx, want.KeyID, want.Bucket, op)
	if errors.Is(err, s3keys.ErrNotPermitted) {
		// Without a valid grant, what a key covers stays as unknown as whether the key exists.
		return nil, nil, sigv4.ErrDenied
	}
	if err != nil {
		return nil, nil, err
	}
	if !slices.Contains(ops, want.Op) || wire.OpenGrant(grantKey, grant, want, h.now()) != nil {
		return nil, nil, sigv4.ErrDenied
	}
	return key, grantKey, nil
}

func (h *S3GatewayHandler) buckets(w http.ResponseWriter, r *http.Request) {
	var request wire.BucketRequest
	if !decodeGateway(w, r, &request) {
		return
	}
	key, err := h.admit(r.Context(), wire.GrantClaims{KeyID: request.AccessKeyID, Op: wire.OpListBuckets}, request.Grant, wire.OpListBuckets)
	if err != nil {
		writeGatewayError(w, err)
		return
	}
	buckets, err := h.storage.ListBuckets(r.Context(), key.ProjectID)
	if err != nil {
		writeGatewayError(w, err)
		return
	}
	reply := wire.BucketsResponse{Buckets: []wire.BucketInfo{}}
	for _, bucket := range buckets {
		if key.Lists(bucket.Name) && bucket.Status != storagesvc.BucketStatusDeleting {
			reply.Buckets = append(reply.Buckets, wire.BucketInfo{Name: bucket.Name, CreatedAt: bucket.CreatedAt})
		}
	}
	writeJSON(w, reply)
}

func (h *S3GatewayHandler) bucket(w http.ResponseWriter, r *http.Request) {
	var request wire.BucketRequest
	if !decodeGateway(w, r, &request) {
		return
	}
	key, err := h.admit(r.Context(), wire.GrantClaims{KeyID: request.AccessKeyID, Op: request.Op, Bucket: request.Bucket}, request.Grant, wire.OpHeadBucket, wire.OpBucketLocation)
	if err != nil {
		writeGatewayError(w, err)
		return
	}
	if _, err := h.storage.S3List(r.Context(), key.ProjectID, request.Bucket, storagesvc.S3ListRequest{MaxKeys: 1}); err != nil {
		writeGatewayError(w, err)
		return
	}
	writeJSON(w, struct{}{})
}

func (h *S3GatewayHandler) objects(w http.ResponseWriter, r *http.Request) {
	var request wire.ListRequest
	if !decodeGateway(w, r, &request) {
		return
	}
	want := wire.GrantClaims{KeyID: request.AccessKeyID, Op: wire.OpListObjects, Bucket: request.Bucket, Subject: request.Prefix}
	key, err := h.admit(r.Context(), want, request.Grant, wire.OpListObjects)
	if err != nil {
		writeGatewayError(w, err)
		return
	}
	page, err := h.storage.S3List(r.Context(), key.ProjectID, request.Bucket, storagesvc.S3ListRequest{
		Prefix: request.Prefix, Delimiter: request.Delimiter, StartAfter: request.StartAfter, Token: request.Token, MaxKeys: request.MaxKeys,
	})
	if err != nil {
		writeGatewayError(w, err)
		return
	}
	reply := wire.ListResponse{Objects: []wire.ObjectInfo{}, CommonPrefixes: page.CommonPrefixes, Truncated: page.Truncated, NextToken: page.NextToken}
	for _, object := range page.Objects {
		reply.Objects = append(reply.Objects, wire.ObjectInfo{
			Key: object.Key, Size: object.Size, ETag: object.ETag, LastModified: object.LastModified, ContentType: object.MimeType,
		})
	}
	writeJSON(w, reply)
}

func (h *S3GatewayHandler) object(w http.ResponseWriter, r *http.Request) {
	var request wire.ObjectRequest
	if !decodeGateway(w, r, &request) {
		return
	}
	op := wire.OpHeadObject
	if request.WithURL {
		op = wire.OpGetObject
	}
	want := wire.GrantClaims{KeyID: request.AccessKeyID, Op: op, Bucket: request.Bucket, Subject: request.Key}
	key, err := h.admit(r.Context(), want, request.Grant, op)
	if err != nil {
		writeGatewayError(w, err)
		return
	}
	link, object, err := "", (*storagesvc.Object)(nil), error(nil)
	if request.WithURL {
		link, object, err = h.storage.S3ReadURL(r.Context(), key.ProjectID, request.Bucket, request.Key)
	} else {
		object, err = h.storage.S3Stat(r.Context(), key.ProjectID, request.Bucket, request.Key)
	}
	if err != nil {
		writeGatewayError(w, err)
		return
	}
	s3object := storagesvc.NewS3Object(object)
	writeJSON(w, wire.ObjectResponse{ObjectInfo: wire.ObjectInfo{
		Key: s3object.Key, Size: s3object.Size, ETag: s3object.ETag, LastModified: s3object.LastModified, ContentType: s3object.MimeType,
	}, URL: link, Metadata: object.UserMetadata})
}

func keyOperation(access s3op.Access) s3keys.Operation {
	switch access {
	case s3op.Write:
		return s3keys.OpWrite
	case s3op.Delete:
		return s3keys.OpDelete
	}
	return s3keys.OpRead
}
