package handler

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/s3gateway/s3op"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/sigv4"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/wire"
	"github.com/excalibase/provisioning-poc/internal/s3keys"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

const (
	defaultTier       = "FREE"
	s3OwnerPrefix     = "s3key:"
	defaultPutContent = "application/octet-stream"
)

type gatewayWriter interface {
	S3BeginPut(ctx context.Context, projectID, bucket, tier string, req storagesvc.S3PutRequest) (*storagesvc.S3PutTicket, error)
	S3ConfirmPut(ctx context.Context, projectID, bucket, tier, ownerID string, done storagesvc.S3PutDone) (*storagesvc.S3Object, error)
	S3DiscardPut(ctx context.Context, projectID, bucket, uploadID string) error
	S3Delete(ctx context.Context, projectID, bucket, key string) error
}

// writeTimeout bounds a write that must run to its end: a copy and the row
// that records it are one change, so a client hanging up must not split them.
const writeTimeout = 10 * time.Minute

func detached(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(r.Context()), writeTimeout)
}

func errNotImplemented() *sigv4.Error {
	return &sigv4.Error{Status: http.StatusNotImplemented, Code: "NotImplemented", Message: "this operation is not supported"}
}

func (h *S3GatewayHandler) tier(projectID string) (string, error) {
	if h.tiers == nil {
		return defaultTier, nil
	}
	return h.tiers(projectID)
}

// putBegin checks a put against the key and the bucket's limits and names the
// staging link for its bytes. The ticket it seals is the only thing that can
// later confirm this upload, so a grant for one key cannot confirm another.
func (h *S3GatewayHandler) putBegin(w http.ResponseWriter, r *http.Request) {
	var request wire.PutRequest
	if h.writer == nil {
		writeGatewayError(w, errNotImplemented())
		return
	}
	if !decodeGateway(w, r, &request) {
		return
	}
	want := wire.GrantClaims{KeyID: request.AccessKeyID, Op: wire.OpPutObject, Bucket: request.Bucket, Subject: request.Key}
	key, grantKey, err := h.admitFor(r.Context(), s3keys.OpWrite, want, request.Grant, wire.OpPutObject)
	if err != nil {
		writeGatewayError(w, err)
		return
	}
	if err := wire.CheckUserMetadata(request.Metadata); err != nil {
		writeGatewayError(w, err)
		return
	}
	tier, err := h.tier(key.ProjectID)
	if err != nil {
		writeGatewayError(w, err)
		return
	}
	contentType := strings.TrimSpace(request.ContentType)
	if contentType == "" {
		contentType = defaultPutContent
	}
	ticket, err := h.writer.S3BeginPut(r.Context(), key.ProjectID, request.Bucket, tier, storagesvc.S3PutRequest{Key: request.Key, MimeType: contentType, Size: request.Size})
	if err != nil {
		writeGatewayError(w, err)
		return
	}
	claims := wire.GrantClaims{KeyID: request.AccessKeyID, Op: wire.OpPutDone, Bucket: request.Bucket, Subject: request.Key, Ref: ticket.UploadID, Expires: h.now().Add(wire.TicketTTL).Unix()}
	writeJSON(w, wire.PutResponse{URL: ticket.URL, Headers: ticket.Headers, UploadID: ticket.UploadID, Ticket: wire.SealGrant(grantKey, claims)})
}

// putDone accepts or discards the staged bytes of the upload its ticket names,
// through the storage service's confirm path: the bytes are read back and the
// bucket's limits and the quota applied before the object exists.
func (h *S3GatewayHandler) putDone(w http.ResponseWriter, r *http.Request) {
	var request wire.PutDoneRequest
	if h.writer == nil {
		writeGatewayError(w, errNotImplemented())
		return
	}
	if !decodeGateway(w, r, &request) {
		return
	}
	want := wire.GrantClaims{KeyID: request.AccessKeyID, Op: wire.OpPutDone, Bucket: request.Bucket, Subject: request.Key, Ref: request.UploadID}
	key, _, err := h.admitFor(r.Context(), s3keys.OpWrite, want, request.Ticket, wire.OpPutDone)
	if err != nil {
		writeGatewayError(w, err)
		return
	}
	if err := wire.CheckUserMetadata(request.Metadata); err != nil {
		writeGatewayError(w, err)
		return
	}
	ctx, cancel := detached(r)
	defer cancel()
	if request.Discard {
		if err := h.writer.S3DiscardPut(ctx, key.ProjectID, request.Bucket, request.UploadID); err != nil {
			writeGatewayError(w, err)
			return
		}
		writeJSON(w, struct{}{})
		return
	}
	tier, err := h.tier(key.ProjectID)
	if err != nil {
		writeGatewayError(w, err)
		return
	}
	accepted, err := h.writer.S3ConfirmPut(ctx, key.ProjectID, request.Bucket, tier, s3OwnerPrefix+key.ID, storagesvc.S3PutDone{Key: request.Key, UploadID: request.UploadID, Metadata: request.Metadata})
	if err != nil {
		writeGatewayError(w, err)
		return
	}
	writeJSON(w, wire.PutDoneResponse{ETag: accepted.ETag})
}

func (h *S3GatewayHandler) deleteOne(w http.ResponseWriter, r *http.Request) {
	var request wire.DeleteRequest
	if h.writer == nil {
		writeGatewayError(w, errNotImplemented())
		return
	}
	if !decodeGateway(w, r, &request) {
		return
	}
	want := wire.GrantClaims{KeyID: request.AccessKeyID, Op: wire.OpDeleteObject, Bucket: request.Bucket, Subject: request.Key}
	key, _, err := h.admitFor(r.Context(), s3keys.OpDelete, want, request.Grant, wire.OpDeleteObject)
	if err != nil {
		writeGatewayError(w, err)
		return
	}
	ctx, cancel := detached(r)
	defer cancel()
	if err := h.writer.S3Delete(ctx, key.ProjectID, request.Bucket, request.Key); err != nil {
		writeGatewayError(w, err)
		return
	}
	writeJSON(w, struct{}{})
}

// deleteMany removes each named key and answers each one's own outcome, as S3
// does: one key's refusal does not stop the others. The grant covers the
// bucket, not the keys, so what a compromised gateway can add is limited to
// the one bucket the key's owner just signed a delete for.
func (h *S3GatewayHandler) deleteMany(w http.ResponseWriter, r *http.Request) {
	var request wire.DeleteManyRequest
	if h.writer == nil {
		writeGatewayError(w, errNotImplemented())
		return
	}
	if !decodeGateway(w, r, &request) {
		return
	}
	want := wire.GrantClaims{KeyID: request.AccessKeyID, Op: wire.OpDeleteObjects, Bucket: request.Bucket}
	key, _, err := h.admitFor(r.Context(), s3keys.OpDelete, want, request.Grant, wire.OpDeleteObjects)
	if err != nil {
		writeGatewayError(w, err)
		return
	}
	if len(request.Keys) == 0 || len(request.Keys) > wire.MaxDeleteKeys {
		writeGatewayError(w, &sigv4.Error{Status: http.StatusBadRequest, Code: "MalformedXML", Message: "a delete names from 1 to 1000 keys"})
		return
	}
	ctx, cancel := detached(r)
	defer cancel()
	reply := wire.DeleteManyResponse{Results: make([]wire.DeleteResult, 0, len(request.Keys))}
	for _, name := range request.Keys {
		reply.Results = append(reply.Results, h.deleteResult(ctx, key.ProjectID, request.Bucket, name))
	}
	writeJSON(w, reply)
}

func (h *S3GatewayHandler) deleteResult(ctx context.Context, projectID, bucket, name string) wire.DeleteResult {
	err := s3op.CheckKey(name)
	if err == nil {
		err = h.writer.S3Delete(ctx, projectID, bucket, name)
	}
	if err == nil {
		return wire.DeleteResult{Key: name}
	}
	if errors.Is(err, storagesvc.ErrBucketNotFound) {
		return wire.DeleteResult{Key: name, Code: "NoSuchBucket", Message: "the specified bucket does not exist"}
	}
	var invalid *storagesvc.ValidationError
	var refused *sigv4.Error
	switch {
	case errors.As(err, &invalid):
		return wire.DeleteResult{Key: name, Code: "InvalidArgument", Message: invalid.Msg}
	case errors.As(err, &refused):
		return wire.DeleteResult{Key: name, Code: refused.Code, Message: refused.Message}
	}
	log.Printf("s3 gateway delete failed: %v", err)
	return wire.DeleteResult{Key: name, Code: "InternalError", Message: "the object could not be deleted; retry"}
}
