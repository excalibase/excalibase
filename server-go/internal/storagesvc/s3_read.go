package storagesvc

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	s3MaxKeys    = 1000
	s3ScanPage   = 1000
	s3ScanBudget = 20000
	// s3ReadURLTTL is how long the gateway's internal read link lives: long
	// enough to start a transfer, which the link's signature does not bound.
	s3ReadURLTTL = time.Minute
)

// InternalReadSigner is an ObjectStore that can also sign links for the
// platform's own network: the S3 gateway reads bytes through them and never
// holds the store's credentials.
type InternalReadSigner interface {
	InternalSignedGetURL(ctx context.Context, projectID, bucketID, key string, ttl time.Duration) (string, error)
}

// S3Object is one catalogue row as an S3 listing shows it.
type S3Object struct {
	Key          string
	Size         int64
	ETag         string
	LastModified time.Time
	MimeType     string
}

// S3ListRequest is one ListObjectsV2 page. Token continues a previous page;
// StartAfter only starts a first one.
type S3ListRequest struct {
	Prefix     string
	Delimiter  string
	StartAfter string
	Token      string
	MaxKeys    int
}

// S3ListResult is a page: keys and rolled-up prefixes together never exceed
// MaxKeys, and NextToken is set exactly when Truncated is.
type S3ListResult struct {
	Objects        []S3Object
	CommonPrefixes []string
	Truncated      bool
	NextToken      string
}

type listCursor struct{ after, skip string }

func (c listCursor) token() string {
	return base64.RawURLEncoding.EncodeToString([]byte(c.after + "\x00" + c.skip))
}

func parseListToken(token string) (listCursor, error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	after, skip, ok := strings.Cut(string(raw), "\x00")
	if err != nil || !ok {
		return listCursor{}, invalidf("the continuation token is not valid")
	}
	return listCursor{after: after, skip: skip}, nil
}

// NewS3Object is a catalogue row as a listing shows it.
func NewS3Object(o *Object) S3Object {
	return S3Object{Key: o.Key, Size: o.Size, ETag: `"` + strings.Trim(o.ETag, `"`) + `"`, LastModified: o.UpdatedAt, MimeType: o.MimeType}
}

// s3Bucket resolves a bucket of this project that is not being deleted.
func (s *Service) s3Bucket(ctx context.Context, projectID, name string) (*Bucket, error) {
	bucket, err := s.store.GetBucket(ctx, projectID, name)
	if err != nil {
		return nil, fmt.Errorf("s3 bucket lookup: %w", err)
	}
	if bucket == nil || bucket.Status == BucketStatusDeleting {
		return nil, ErrBucketNotFound
	}
	return bucket, nil
}

// S3List lists from the catalogue, which is authoritative: bytes with no row
// are not there. Rolling keys up into prefixes scans the rows under the
// prefix, bounded per request; a request that hits the bound answers a short,
// truncated page and the client carries on.
func (s *Service) S3List(ctx context.Context, projectID, bucketName string, req S3ListRequest) (*S3ListResult, error) {
	bucket, err := s.s3Bucket(ctx, projectID, bucketName)
	if err != nil {
		return nil, err
	}
	if err := validateKeyPrefix(req.Prefix); err != nil {
		return nil, err
	}
	cursor := listCursor{after: req.StartAfter}
	if req.Token != "" {
		if cursor, err = parseListToken(req.Token); err != nil {
			return nil, err
		}
	}
	limit := req.MaxKeys
	if limit <= 0 || limit > s3MaxKeys {
		limit = s3MaxKeys
	}
	return s.scanList(ctx, bucket.ID, req, cursor, limit)
}

// lister walks catalogue rows in key order, collecting a page.
type lister struct {
	req    S3ListRequest
	limit  int
	cursor listCursor
	resume listCursor
	result *S3ListResult
}

// take handles one row; full is true when the page is complete and the row
// belongs to the next one.
func (l *lister) take(row *Object) (full bool) {
	l.cursor.after = row.Key
	if l.cursor.skip != "" && strings.HasPrefix(row.Key, l.cursor.skip) {
		return false
	}
	if len(l.result.Objects)+len(l.result.CommonPrefixes) == l.limit {
		return true
	}
	l.resume = listCursor{after: row.Key}
	if rolled := rollUp(l.req.Prefix, l.req.Delimiter, row.Key); rolled != "" {
		l.result.CommonPrefixes = append(l.result.CommonPrefixes, rolled)
		l.cursor.skip, l.resume.skip = rolled, rolled
		return false
	}
	l.result.Objects = append(l.result.Objects, NewS3Object(row))
	return false
}

func (s *Service) scanList(ctx context.Context, bucketID string, req S3ListRequest, cursor listCursor, limit int) (*S3ListResult, error) {
	l := &lister{req: req, limit: limit, cursor: cursor, resume: cursor, result: &S3ListResult{Objects: []S3Object{}, CommonPrefixes: []string{}}}
	for scanned := 0; scanned < s3ScanBudget; {
		rows, more, err := s.store.ListObjects(ctx, bucketID, req.Prefix, s3ScanPage, l.cursor.after)
		if err != nil {
			return nil, fmt.Errorf("s3 listing scan: %w", err)
		}
		for i := range rows {
			scanned++
			if l.take(&rows[i]) {
				l.result.Truncated, l.result.NextToken = true, l.resume.token()
				return l.result, nil
			}
		}
		if more == "" {
			return l.result, nil
		}
	}
	l.result.Truncated, l.result.NextToken = true, l.cursor.token()
	return l.result, nil
}

// rollUp is the common prefix a key falls under, "" for a key listed as itself.
func rollUp(prefix, delimiter, key string) string {
	if delimiter == "" {
		return ""
	}
	rest := strings.TrimPrefix(key, prefix)
	if i := strings.Index(rest, delimiter); i >= 0 {
		return prefix + rest[:i+len(delimiter)]
	}
	return ""
}

// S3Stat is an object's catalogue row. A key that is not a legal key, or has
// bytes but no row, is not found.
func (s *Service) S3Stat(ctx context.Context, projectID, bucketName, key string) (*Object, error) {
	bucket, err := s.s3Bucket(ctx, projectID, bucketName)
	if err != nil {
		return nil, err
	}
	if validateObjectKey(key) != nil {
		return nil, ErrObjectNotFound
	}
	obj, err := s.store.GetObject(ctx, bucket.ID, key)
	if err != nil {
		return nil, fmt.Errorf("load object: %w", err)
	}
	if obj == nil {
		return nil, ErrObjectNotFound
	}
	return obj, nil
}

// S3ReadURL is S3Stat plus a short-lived link on the platform's network to
// the object's bytes.
func (s *Service) S3ReadURL(ctx context.Context, projectID, bucketName, key string) (string, *Object, error) {
	obj, err := s.S3Stat(ctx, projectID, bucketName, key)
	if err != nil {
		return "", nil, err
	}
	signer, ok := s.objects.(InternalReadSigner)
	if !ok {
		return "", nil, errors.New("the object store cannot sign internal links")
	}
	link, err := signer.InternalSignedGetURL(ctx, projectID, obj.BucketID, key, s3ReadURLTTL)
	if err != nil {
		return "", nil, err
	}
	return link, obj, nil
}
