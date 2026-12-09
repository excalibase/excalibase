package handler

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/s3gateway/sigv4"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/wire"
	"github.com/excalibase/provisioning-poc/internal/s3keys"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

type gatewayMultipart interface {
	S3CreateMultipart(ctx context.Context, projectID, bucket, tier, key, mimeType string) (*storagesvc.MultipartRef, error)
	S3PartLink(ctx context.Context, projectID, bucket, tier string, ref storagesvc.MultipartRef, number int32, size int64) (string, error)
	S3CompleteMultipart(ctx context.Context, projectID, bucket, tier, ownerID string, done storagesvc.S3Completion) (*storagesvc.S3Object, error)
	S3AbortMultipart(ctx context.Context, projectID, bucket string, ref storagesvc.MultipartRef) error
	S3ListParts(ctx context.Context, projectID, bucket string, ref storagesvc.MultipartRef, after, limit int32) (*storagesvc.S3PartsPage, error)
}

const refSeparator = "|"

func (h *S3GatewayHandler) multipartReady(w http.ResponseWriter) bool {
	if h.multipart == nil {
		writeGatewayError(w, errNotImplemented())
		return false
	}
	return true
}

// multipartCall decodes a call on an open upload and admits it: the call's own
// grant for exactly this key and operation, then the upload id, which only the
// key that started the upload opens and which is good for one object. A key
// that lost its write flag, or an id from another key, object or bucket, gets
// the one denial.
func (h *S3GatewayHandler) multipartCall(w http.ResponseWriter, r *http.Request, request *wire.MultipartUpload, op string, decode func() bool) (*s3keys.Key, storagesvc.MultipartRef, bool) {
	if !h.multipartReady(w) || !decode() {
		return nil, storagesvc.MultipartRef{}, false
	}
	want := wire.GrantClaims{KeyID: request.AccessKeyID, Op: op, Bucket: request.Bucket, Subject: request.Key}
	key, grantKey, err := h.admitFor(r.Context(), s3keys.OpWrite, want, request.Grant, op)
	if err != nil {
		writeGatewayError(w, err)
		return nil, storagesvc.MultipartRef{}, false
	}
	upload := wire.GrantClaims{KeyID: request.AccessKeyID, Op: wire.OpMultipart, Bucket: request.Bucket, Subject: request.Key}
	ref, err := wire.OpenGrantRef(grantKey, request.UploadID, upload, h.now())
	staging, backend, cut := strings.Cut(ref, refSeparator)
	if err != nil || !cut {
		writeGatewayError(w, sigv4.ErrDenied)
		return nil, storagesvc.MultipartRef{}, false
	}
	return key, storagesvc.MultipartRef{StagingID: staging, BackendID: backend}, true
}

func (h *S3GatewayHandler) multipartCreate(w http.ResponseWriter, r *http.Request) {
	var request wire.MultipartCreateRequest
	if !h.multipartReady(w) || !decodeGateway(w, r, &request) {
		return
	}
	want := wire.GrantClaims{KeyID: request.AccessKeyID, Op: wire.OpCreateMultipart, Bucket: request.Bucket, Subject: request.Key}
	key, grantKey, err := h.admitFor(r.Context(), s3keys.OpWrite, want, request.Grant, wire.OpCreateMultipart)
	if err != nil {
		writeGatewayError(w, err)
		return
	}
	contentType := strings.TrimSpace(request.ContentType)
	if contentType == "" {
		contentType = defaultPutContent
	}
	tier, err := h.tier(key.ProjectID)
	if err != nil {
		writeGatewayError(w, err)
		return
	}
	ref, err := h.multipart.S3CreateMultipart(r.Context(), key.ProjectID, request.Bucket, tier, request.Key, contentType)
	if err != nil {
		writeGatewayError(w, err)
		return
	}
	claims := wire.GrantClaims{
		KeyID: request.AccessKeyID, Op: wire.OpMultipart, Bucket: request.Bucket, Subject: request.Key,
		Ref: ref.StagingID + refSeparator + ref.BackendID, Expires: h.now().Add(wire.MultipartTTL).Unix(),
	}
	writeJSON(w, wire.MultipartCreateResponse{UploadID: wire.SealGrant(grantKey, claims)})
}

func (h *S3GatewayHandler) multipartPart(w http.ResponseWriter, r *http.Request) {
	var request wire.MultipartPartRequest
	key, ref, ok := h.multipartCall(w, r, &request.MultipartUpload, wire.OpUploadPart, func() bool { return decodeGateway(w, r, &request) })
	if !ok {
		return
	}
	tier, err := h.tier(key.ProjectID)
	if err != nil {
		writeGatewayError(w, err)
		return
	}
	link, err := h.multipart.S3PartLink(r.Context(), key.ProjectID, request.Bucket, tier, ref, request.PartNumber, request.Size)
	if err != nil {
		writeGatewayError(w, err)
		return
	}
	writeJSON(w, wire.MultipartPartResponse{URL: link, Headers: map[string]string{"Content-Length": strconv.FormatInt(request.Size, 10)}})
}

func (h *S3GatewayHandler) multipartComplete(w http.ResponseWriter, r *http.Request) {
	var request wire.MultipartCompleteRequest
	key, ref, ok := h.multipartCall(w, r, &request.MultipartUpload, wire.OpCompleteMultipart, func() bool { return decodeGateway(w, r, &request) })
	if !ok {
		return
	}
	tier, err := h.tier(key.ProjectID)
	if err != nil {
		writeGatewayError(w, err)
		return
	}
	parts := make([]storagesvc.S3Part, 0, len(request.Parts))
	for _, p := range request.Parts {
		parts = append(parts, storagesvc.S3Part{Number: p.Number, ETag: p.ETag})
	}
	ctx, cancel := detached(r)
	defer cancel()
	accepted, err := h.multipart.S3CompleteMultipart(ctx, key.ProjectID, request.Bucket, tier, s3OwnerPrefix+key.ID, storagesvc.S3Completion{Key: request.Key, Ref: ref, Parts: parts})
	if err != nil {
		writeGatewayError(w, err)
		return
	}
	writeJSON(w, wire.PutDoneResponse{ETag: accepted.ETag})
}

func (h *S3GatewayHandler) multipartAbort(w http.ResponseWriter, r *http.Request) {
	var request wire.MultipartUpload
	key, ref, ok := h.multipartCall(w, r, &request, wire.OpAbortMultipart, func() bool { return decodeGateway(w, r, &request) })
	if !ok {
		return
	}
	if err := h.multipart.S3AbortMultipart(r.Context(), key.ProjectID, request.Bucket, ref); err != nil {
		writeGatewayError(w, err)
		return
	}
	writeJSON(w, struct{}{})
}

func (h *S3GatewayHandler) multipartParts(w http.ResponseWriter, r *http.Request) {
	var request wire.MultipartListRequest
	key, ref, ok := h.multipartCall(w, r, &request.MultipartUpload, wire.OpListParts, func() bool { return decodeGateway(w, r, &request) })
	if !ok {
		return
	}
	page, err := h.multipart.S3ListParts(r.Context(), key.ProjectID, request.Bucket, ref, request.After, request.MaxParts)
	if err != nil {
		writeGatewayError(w, err)
		return
	}
	reply := wire.MultipartListResponse{Parts: make([]wire.PartInfo, 0, len(page.Parts)), Truncated: page.Truncated, NextAfter: page.NextAfter}
	for _, p := range page.Parts {
		reply.Parts = append(reply.Parts, wire.PartInfo{Number: p.Number, ETag: p.ETag, Size: p.Size, LastModified: time.Unix(p.LastModified, 0).UTC()})
	}
	writeJSON(w, reply)
}

// The storage service carries every call; a service that lost one would turn
// the feature off silently, because the handler looks them up by interface.
var (
	_ gatewayStorage   = (*storagesvc.Service)(nil)
	_ gatewayWriter    = (*storagesvc.Service)(nil)
	_ gatewayMultipart = (*storagesvc.Service)(nil)
)
