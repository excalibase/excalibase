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
)

// Names lists every call, for mounting and policy.
var Names = []string{Authorize, Buckets, Bucket, Objects, Object}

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
}

// ErrorBody is a refusal in S3's terms; the gateway turns it into XML.
type ErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Status  int    `json:"status"`
}
