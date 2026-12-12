// Package s3op names what a signed S3 request asks for: the operation, the
// bucket and key, and whether it reads, writes or deletes. The gateway and
// the control plane both read it from the canonical request the client
// signed, so neither acts on anything the client did not sign.
package s3op

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/s3gateway/sigv4"
)

// Kind is one S3 operation.
type Kind int

const (
	NotImplemented Kind = iota
	ListBuckets
	HeadBucket
	BucketLocation
	ListObjects
	GetObject
	HeadObject
	PutObject
	DeleteObject
	DeleteObjects
	CreateMultipart
	UploadPart
	CompleteMultipart
	AbortMultipart
	ListParts
)

// Name is the operation's name in the control plane's grants; operations the
// gateway does not serve all share one, which no call accepts.
func (k Kind) Name() string {
	if name, ok := kindNames[k]; ok {
		return name
	}
	return "Other"
}

var kindNames = map[Kind]string{
	ListBuckets: "ListBuckets", HeadBucket: "HeadBucket", BucketLocation: "BucketLocation",
	ListObjects: "ListObjects", GetObject: "GetObject", HeadObject: "HeadObject",
	PutObject: "PutObject", DeleteObject: "DeleteObject", DeleteObjects: "DeleteObjects",
	CreateMultipart: "CreateMultipart", UploadPart: "UploadPart", CompleteMultipart: "CompleteMultipart",
	AbortMultipart: "AbortMultipart", ListParts: "ListParts",
}

// Access is what a request needs of a key.
type Access int

const (
	Read Access = iota
	Write
	Delete
)

// Request is a parsed request. Op is what it needs of a key, also when the
// operation is not implemented, so an unauthorised caller learns nothing.
type Request struct {
	Kind   Kind
	Bucket string
	Key    string
	Op     Access
}

const paramUploadID = "uploadId"

var bucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)

// sdkParams ride along on requests without changing what they do.
var sdkParams = map[string]bool{"x-id": true}

var allowedParams = map[Kind]map[string]bool{
	BucketLocation:    {"location": true},
	ListObjects:       {"list-type": true, "prefix": true, "delimiter": true, "max-keys": true, "continuation-token": true, "start-after": true, "encoding-type": true, "fetch-owner": true},
	DeleteObjects:     {"delete": true},
	CreateMultipart:   {"uploads": true},
	UploadPart:        {"partNumber": true, paramUploadID: true},
	CompleteMultipart: {paramUploadID: true},
	AbortMultipart:    {paramUploadID: true},
	ListParts:         {paramUploadID: true, "max-parts": true, "part-number-marker": true},
}

func verbOp(method string) Access {
	switch method {
	case http.MethodGet, http.MethodHead:
		return Read
	case http.MethodDelete:
		return Delete
	}
	return Write
}

// Parse reads a request's method, decoded path and query. A path that does not
// name a bucket and a clean key is an error, never a different bucket.
func Parse(method, path string, query url.Values) (Request, error) {
	if path == "/" {
		return classify(Request{Op: Read}, method, query), nil
	}
	bucket, key, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	if !bucketName.MatchString(bucket) {
		return Request{}, &sigv4.Error{Status: http.StatusBadRequest, Code: "InvalidBucketName", Message: "the bucket name is not valid"}
	}
	if err := CheckKey(key); err != nil {
		return Request{}, err
	}
	return classify(Request{Bucket: bucket, Key: key}, method, query), nil
}

// CheckKey refuses a key that could name anything but one object of a bucket.
func CheckKey(key string) error {
	if key == "" {
		return nil
	}
	if strings.ContainsRune(key, '\\') {
		return invalidKey()
	}
	for _, segment := range strings.Split(key, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return invalidKey()
		}
	}
	return nil
}

func invalidKey() error {
	return &sigv4.Error{Status: http.StatusBadRequest, Code: "InvalidArgument", Message: "the object key is not valid"}
}

func classify(r Request, method string, query url.Values) Request {
	r.Op = verbOp(method)
	r.Kind = kindOf(r, method, query)
	switch r.Kind {
	case DeleteObjects:
		r.Op = Delete
	case AbortMultipart, ListParts:
		r.Op = Write
	}
	if r.Kind != NotImplemented && !paramsAllowed(r.Kind, query) {
		r.Kind = NotImplemented
	}
	return r
}

func kindOf(r Request, method string, query url.Values) Kind {
	switch {
	case r.Bucket == "":
		if method == http.MethodGet {
			return ListBuckets
		}
	case r.Key == "":
		return bucketKind(method, query)
	default:
		return objectKind(method, query)
	}
	return NotImplemented
}

func bucketKind(method string, query url.Values) Kind {
	switch {
	case method == http.MethodHead:
		return HeadBucket
	case method == http.MethodPost && query.Has("delete"):
		return DeleteObjects
	case method == http.MethodGet && query.Has("location"):
		return BucketLocation
	case method == http.MethodGet && query.Get("list-type") == "2":
		return ListObjects
	}
	return NotImplemented
}

func objectKind(method string, query url.Values) Kind {
	upload := query.Has(paramUploadID)
	switch method {
	case http.MethodGet:
		return pick(upload, ListParts, GetObject)
	case http.MethodHead:
		return HeadObject
	case http.MethodPut:
		return pick(upload && query.Has("partNumber"), UploadPart, pick(upload, NotImplemented, PutObject))
	case http.MethodDelete:
		return pick(upload, AbortMultipart, DeleteObject)
	case http.MethodPost:
		return pick(query.Has("uploads"), CreateMultipart, pick(upload, CompleteMultipart, NotImplemented))
	}
	return NotImplemented
}

func pick(condition bool, yes, no Kind) Kind {
	if condition {
		return yes
	}
	return no
}

func paramsAllowed(kind Kind, query url.Values) bool {
	for name := range query {
		if !sdkParams[name] && !allowedParams[kind][name] {
			return false
		}
	}
	return true
}
