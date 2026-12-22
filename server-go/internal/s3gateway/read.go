package s3gateway

import (
	"errors"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/s3gateway/s3op"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/sigv4"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/wire"
)

const maxKeysLimit = 1000

func (s *Server) listBuckets(w http.ResponseWriter, r *http.Request, c caller) {
	buckets, err := s.cfg.Control.Buckets(r.Context(), c.bucketCall(wire.OpListBuckets, ""))
	if err != nil {
		writeError(w, r, err)
		return
	}
	reply := listAllMyBuckets{Xmlns: s3Namespace, Owner: owner{ID: "excalibase", DisplayName: "excalibase"}, Buckets: []bucket{}}
	for _, b := range buckets {
		reply.Buckets = append(reply.Buckets, bucket{Name: b.Name, CreationDate: iso(b.CreatedAt)})
	}
	writeXML(w, http.StatusOK, reply)
}

func (s *Server) headBucket(w http.ResponseWriter, r *http.Request, c caller, name string) {
	if err := s.cfg.Control.Bucket(r.Context(), c.bucketCall(wire.OpHeadBucket, name)); err != nil {
		writeError(w, r, err)
		return
	}
	w.Header().Set("X-Amz-Bucket-Region", wire.Region)
	w.WriteHeader(http.StatusOK)
}

func (s *Server) bucketLocation(w http.ResponseWriter, r *http.Request, c caller, name string) {
	if err := s.cfg.Control.Bucket(r.Context(), c.bucketCall(wire.OpBucketLocation, name)); err != nil {
		writeError(w, r, err)
		return
	}
	writeXML(w, http.StatusOK, locationConstraint{Xmlns: s3Namespace, Region: wire.Region})
}

func (s *Server) listObjects(w http.ResponseWriter, r *http.Request, c caller, name string) {
	query := c.query
	maxKeys, err := parseMaxKeys(query.Get("max-keys"))
	if err != nil {
		writeError(w, r, err)
		return
	}
	encoding := query.Get("encoding-type")
	if encoding != "" && encoding != "url" {
		writeError(w, r, &sigv4.Error{Status: http.StatusBadRequest, Code: codeInvalidArg, Message: "encoding-type must be url"})
		return
	}
	page, err := s.cfg.Control.List(r.Context(), wire.ListRequest{
		AccessKeyID: c.keyID, Grant: c.grant, Bucket: name, Prefix: query.Get("prefix"), Delimiter: query.Get("delimiter"),
		StartAfter: query.Get("start-after"), Token: query.Get("continuation-token"), MaxKeys: max(maxKeys, 1),
	})
	if err != nil {
		writeError(w, r, err)
		return
	}
	if maxKeys == 0 {
		page = &wire.ListResponse{}
	}
	writeXML(w, http.StatusOK, listResult(name, query, encoding == "url", maxKeys, page))
}

// withoutLink drops the request URL a transport error carries: the link is a
// presigned one and good for a minute.
func withoutLink(err error) error {
	var failed *url.Error
	if errors.As(err, &failed) {
		return failed.Err
	}
	return err
}

func parseMaxKeys(raw string) (int, error) {
	if raw == "" {
		return maxKeysLimit, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 0 {
		return 0, &sigv4.Error{Status: http.StatusBadRequest, Code: codeInvalidArg, Message: "max-keys must be a number from 0 to 1000"}
	}
	return min(value, maxKeysLimit), nil
}

func listResult(name string, query url.Values, encoded bool, maxKeys int, page *wire.ListResponse) listBucketResult {
	result := listBucketResult{
		Xmlns: s3Namespace, Name: name, MaxKeys: maxKeys, IsTruncated: page.Truncated,
		Prefix:    urlEncodeIf(encoded, query.Get("prefix")),
		Delimiter: urlEncodeIf(encoded, query.Get("delimiter")), StartAfter: urlEncodeIf(encoded, query.Get("start-after")),
		ContinuationToken: query.Get("continuation-token"), NextContinuationToken: page.NextToken,
		KeyCount: len(page.Objects) + len(page.CommonPrefixes), Contents: []listedObject{}, CommonPrefixes: []commonPrefixes{},
	}
	if encoded {
		result.EncodingType = "url"
	}
	for _, o := range page.Objects {
		result.Contents = append(result.Contents, listedObject{
			Key: urlEncodeIf(encoded, o.Key), LastModified: iso(o.LastModified), ETag: o.ETag, Size: o.Size, StorageClass: "STANDARD",
		})
	}
	for _, p := range page.CommonPrefixes {
		result.CommonPrefixes = append(result.CommonPrefixes, commonPrefixes{Prefix: urlEncodeIf(encoded, p)})
	}
	return result
}

func (s *Server) getObject(w http.ResponseWriter, r *http.Request, c caller, request s3op.Request) {
	reading := request.Kind == s3op.GetObject
	info, err := s.cfg.Control.Object(r.Context(), wire.ObjectRequest{AccessKeyID: c.keyID, Grant: c.grant, Bucket: request.Bucket, Key: request.Key, WithURL: reading})
	if err != nil {
		writeError(w, r, err)
		return
	}
	setObjectHeaders(w, info)
	if status := conditionStatus(r, info); status != 0 {
		w.WriteHeader(status)
		return
	}
	if !reading {
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size, 10))
		w.WriteHeader(http.StatusOK)
		return
	}
	s.streamObject(w, r, info)
}

func setObjectHeaders(w http.ResponseWriter, info *wire.ObjectResponse) {
	contentType := info.ContentType
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	w.Header().Set(headerContentType, contentType)
	w.Header().Set("ETag", info.ETag)
	w.Header().Set("Last-Modified", info.LastModified.UTC().Format(http.TimeFormat))
	w.Header().Set("Accept-Ranges", "bytes")
	setMetadataHeaders(w, info.Metadata)
}

// conditionStatus answers If-Match and If-None-Match from the catalogue's ETag.
func conditionStatus(r *http.Request, info *wire.ObjectResponse) int {
	if match := r.Header.Get("If-Match"); match != "" && !etagListed(match, info.ETag) {
		return http.StatusPreconditionFailed
	}
	if none := r.Header.Get("If-None-Match"); none != "" && etagListed(none, info.ETag) {
		return http.StatusNotModified
	}
	return 0
}

func etagListed(header, etag string) bool {
	for _, candidate := range strings.Split(header, ",") {
		candidate = strings.TrimSpace(candidate)
		if candidate == "*" || strings.TrimPrefix(candidate, "W/") == etag {
			return true
		}
	}
	return false
}

// streamObject copies the bytes from the internal link to the client as they
// arrive; an object is never held whole. A Range request is the store's to
// answer.
func (s *Server) streamObject(w http.ResponseWriter, r *http.Request, info *wire.ObjectResponse) {
	upstream, err := http.NewRequestWithContext(r.Context(), http.MethodGet, info.URL, nil)
	if err != nil {
		writeError(w, r, unavailable())
		return
	}
	if byteRange := r.Header.Get("Range"); byteRange != "" {
		upstream.Header.Set("Range", byteRange)
	}
	resp, err := s.cfg.Store.Do(upstream)
	if err != nil {
		log.Printf("s3 gateway: read from the object store: %v", withoutLink(err))
		writeError(w, r, unavailable())
		return
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK, http.StatusPartialContent:
	case http.StatusNotFound:
		writeError(w, r, &sigv4.Error{Status: http.StatusNotFound, Code: "NoSuchKey", Message: "the specified key does not exist"})
		return
	case http.StatusRequestedRangeNotSatisfiable:
		writeError(w, r, &sigv4.Error{Status: http.StatusRequestedRangeNotSatisfiable, Code: "InvalidRange", Message: "the requested range is not satisfiable"})
		return
	default:
		log.Printf("s3 gateway: the object store answered %d", resp.StatusCode)
		writeError(w, r, unavailable())
		return
	}
	for _, name := range []string{"Content-Length", "Content-Range"} {
		if value := resp.Header.Get(name); value != "" {
			w.Header().Set(name, value)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_ = http.NewResponseController(w).Flush()
	if err := copyStalling(w, resp.Body, s.cfg.WriteStall); err != nil && !errors.Is(err, r.Context().Err()) {
		log.Printf("s3 gateway: stream cut short: %v", err)
	}
}
