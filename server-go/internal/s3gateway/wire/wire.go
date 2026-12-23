// Package wire is the shape of the calls between the S3 gateway and the
// control plane. The gateway holds no database, vault or store credentials
// (ADR 0044): everything it knows about keys, buckets and objects comes back
// in these answers.
package wire

import "time"

// Region is the region clients are told to sign with; the gateway accepts any.
const Region = "us-east-1"

// Path is where the control plane serves the gateway's calls.
const Path = "/internal/s3gateway/"

const (
	Authorize = "authorize"
	Buckets   = "buckets"
	Bucket    = "bucket"
	Objects   = "objects"
	Object    = "object"
	Put       = "put"
	PutDone   = "putdone"
	Delete    = "delete"
	// DeleteMany is DeleteObjects.
	DeleteMany = "deletemany"
	// The multipart calls.
	MultipartCreate   = "mpcreate"
	MultipartPart     = "mppart"
	MultipartComplete = "mpcomplete"
	MultipartAbort    = "mpabort"
	MultipartParts    = "mpparts"
)

// Names lists every call, for mounting and policy.
var Names = []string{Authorize, Buckets, Bucket, Objects, Object, Put, PutDone, Delete, DeleteMany, MultipartCreate, MultipartPart, MultipartComplete, MultipartAbort, MultipartParts}

// AuthorizeResponse is a signature accepted for an operation the key may do.
// Grant proves it to the later calls; see GrantClaims.
type AuthorizeResponse struct {
	Grant string `json:"grant"`
}

// BucketRequest names a bucket for a key; empty lists the key's buckets. Op is
// the operation the grant was issued for.
type BucketRequest struct {
	AccessKeyID string `json:"accessKeyId"`
	Grant       string `json:"grant"`
	Op          string `json:"op"`
	Bucket      string `json:"bucket,omitempty"`
}

type BucketInfo struct {
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"createdAt"`
}

type BucketsResponse struct {
	Buckets []BucketInfo `json:"buckets"`
}

type ListRequest struct {
	AccessKeyID string `json:"accessKeyId"`
	Grant       string `json:"grant"`
	Bucket      string `json:"bucket"`
	Prefix      string `json:"prefix,omitempty"`
	Delimiter   string `json:"delimiter,omitempty"`
	StartAfter  string `json:"startAfter,omitempty"`
	Token       string `json:"token,omitempty"`
	MaxKeys     int    `json:"maxKeys,omitempty"`
}

type ObjectInfo struct {
	Key          string    `json:"key"`
	Size         int64     `json:"size"`
	ETag         string    `json:"etag"`
	LastModified time.Time `json:"lastModified"`
	ContentType  string    `json:"contentType,omitempty"`
}

type ListResponse struct {
	Objects        []ObjectInfo `json:"objects"`
	CommonPrefixes []string     `json:"commonPrefixes"`
	Truncated      bool         `json:"truncated"`
	NextToken      string       `json:"nextToken,omitempty"`
}

type ObjectRequest struct {
	AccessKeyID string `json:"accessKeyId"`
	Grant       string `json:"grant"`
	Bucket      string `json:"bucket"`
	Key         string `json:"key"`
	WithURL     bool   `json:"withUrl,omitempty"`
}

// ObjectResponse carries the link to the bytes when asked for.
type ObjectResponse struct {
	ObjectInfo
	URL string `json:"url,omitempty"`
	// Metadata is the object's user-defined metadata, names in lowercase without the header prefix.
	Metadata map[string]string `json:"metadata,omitempty"`
}

// ErrorBody is a refusal in S3's terms; the gateway turns it into XML.
type ErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Status  int    `json:"status"`
}

// PutRequest opens a single-part put: what the client declared about the
// object. The reply names where the bytes go.
type PutRequest struct {
	AccessKeyID string `json:"accessKeyId"`
	Grant       string `json:"grant"`
	Bucket      string `json:"bucket"`
	Key         string `json:"key"`
	Size        int64  `json:"size"`
	ContentType string `json:"contentType,omitempty"`
	// Metadata is the client's x-amz-meta-* headers, names in lowercase without the prefix.
	Metadata map[string]string `json:"metadata,omitempty"`
}

// PutResponse is a link on the platform's network onto a staging key, the
// headers it pins, and the ticket that later confirms or discards exactly this
// upload and nothing else.
type PutResponse struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Ticket  string            `json:"ticket"`
	// UploadID names the staged bytes, to the ticket's own check.
	UploadID string `json:"uploadId"`
}

// PutDoneRequest closes a put: Ticket is the one PutResponse gave. Discard
// drops the staged bytes instead of accepting them.
type PutDoneRequest struct {
	AccessKeyID string `json:"accessKeyId"`
	Ticket      string `json:"ticket"`
	Bucket      string `json:"bucket"`
	Key         string `json:"key"`
	UploadID    string `json:"uploadId"`
	Discard     bool   `json:"discard,omitempty"`
	// Metadata is the object's user-defined metadata, recorded with the object when the upload is accepted.
	Metadata map[string]string `json:"metadata,omitempty"`
}

type PutDoneResponse struct {
	ETag string `json:"etag"`
}

// DeleteRequest removes one object.
type DeleteRequest struct {
	AccessKeyID string `json:"accessKeyId"`
	Grant       string `json:"grant"`
	Bucket      string `json:"bucket"`
	Key         string `json:"key"`
}

// DeleteManyRequest removes up to MaxDeleteKeys objects of one bucket.
type DeleteManyRequest struct {
	AccessKeyID string   `json:"accessKeyId"`
	Grant       string   `json:"grant"`
	Bucket      string   `json:"bucket"`
	Keys        []string `json:"keys"`
}

// MaxDeleteKeys is S3's own limit for one DeleteObjects call.
const MaxDeleteKeys = 1000

type DeleteResult struct {
	Key     string `json:"key"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

type DeleteManyResponse struct {
	Results []DeleteResult `json:"results"`
}

// MultipartCreateRequest starts a multipart upload; the reply's UploadID is
// what the client carries on every later call.
type MultipartCreateRequest struct {
	AccessKeyID string `json:"accessKeyId"`
	Grant       string `json:"grant"`
	Bucket      string `json:"bucket"`
	Key         string `json:"key"`
	ContentType string `json:"contentType,omitempty"`
	// Metadata is the client's x-amz-meta-* headers, names in lowercase without the prefix. The control plane
	// seals it into the upload id, so it reaches CompleteMultipartUpload without being stored anywhere.
	Metadata map[string]string `json:"metadata,omitempty"`
}

type MultipartCreateResponse struct {
	UploadID string `json:"uploadId"`
}

// MultipartUpload names an upload on a later call: the grant of that call and
// the upload id the start gave.
type MultipartUpload struct {
	AccessKeyID string `json:"accessKeyId"`
	Grant       string `json:"grant"`
	Bucket      string `json:"bucket"`
	Key         string `json:"key"`
	UploadID    string `json:"uploadId"`
}

type MultipartPartRequest struct {
	MultipartUpload
	PartNumber int32 `json:"partNumber"`
	Size       int64 `json:"size"`
}

// MultipartPartResponse is the staging link for one part and the headers it pins.
type MultipartPartResponse struct {
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
}

type PartRef struct {
	Number int32  `json:"number"`
	ETag   string `json:"etag"`
}

type MultipartCompleteRequest struct {
	MultipartUpload
	Parts []PartRef `json:"parts"`
}

type MultipartListRequest struct {
	MultipartUpload
	After    int32 `json:"after,omitempty"`
	MaxParts int32 `json:"maxParts,omitempty"`
}

type PartInfo struct {
	Number       int32     `json:"number"`
	ETag         string    `json:"etag"`
	Size         int64     `json:"size"`
	LastModified time.Time `json:"lastModified"`
}

type MultipartListResponse struct {
	Parts     []PartInfo `json:"parts"`
	Truncated bool       `json:"truncated"`
	NextAfter int32      `json:"nextAfter,omitempty"`
}
