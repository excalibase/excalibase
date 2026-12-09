package s3gateway

import (
	"encoding/xml"
	"errors"
	"net/http"
	"net/url"
	"time"

	"github.com/excalibase/provisioning-poc/internal/s3gateway/sigv4"
)

const (
	headerContentType = "Content-Type"
	codeSlowDown      = "SlowDown"
	codeInvalidArg    = "InvalidArgument"
	codeMalformedXML  = "MalformedXML"
)

func slowDown(message string) *sigv4.Error {
	return &sigv4.Error{Status: http.StatusServiceUnavailable, Code: codeSlowDown, Message: message}
}

const s3Namespace = "http://s3.amazonaws.com/doc/2006-03-01/" // NOSONAR: S3's XML namespace is this exact URI; nothing is fetched

type errorBody struct {
	XMLName   xml.Name `xml:"Error"`
	Code      string   `xml:"Code"`
	Message   string   `xml:"Message"`
	Resource  string   `xml:"Resource,omitempty"`
	RequestID string   `xml:"RequestId"`
}

type listAllMyBuckets struct {
	XMLName xml.Name `xml:"ListAllMyBucketsResult"`
	Xmlns   string   `xml:"xmlns,attr"`
	Owner   owner    `xml:"Owner"`
	Buckets []bucket `xml:"Buckets>Bucket"`
}

type owner struct {
	ID          string `xml:"ID"`
	DisplayName string `xml:"DisplayName"`
}

type bucket struct {
	Name         string `xml:"Name"`
	CreationDate string `xml:"CreationDate"`
}

type locationConstraint struct {
	XMLName xml.Name `xml:"LocationConstraint"`
	Xmlns   string   `xml:"xmlns,attr"`
	Region  string   `xml:",chardata"`
}

type listBucketResult struct {
	XMLName               xml.Name         `xml:"ListBucketResult"`
	Xmlns                 string           `xml:"xmlns,attr"`
	Name                  string           `xml:"Name"`
	Prefix                string           `xml:"Prefix"`
	Delimiter             string           `xml:"Delimiter,omitempty"`
	MaxKeys               int              `xml:"MaxKeys"`
	KeyCount              int              `xml:"KeyCount"`
	IsTruncated           bool             `xml:"IsTruncated"`
	ContinuationToken     string           `xml:"ContinuationToken,omitempty"`
	NextContinuationToken string           `xml:"NextContinuationToken,omitempty"`
	StartAfter            string           `xml:"StartAfter,omitempty"`
	EncodingType          string           `xml:"EncodingType,omitempty"`
	Contents              []listedObject   `xml:"Contents"`
	CommonPrefixes        []commonPrefixes `xml:"CommonPrefixes"`
}

type listedObject struct {
	Key          string `xml:"Key"`
	LastModified string `xml:"LastModified"`
	ETag         string `xml:"ETag"`
	Size         int64  `xml:"Size"`
	StorageClass string `xml:"StorageClass"`
}

type commonPrefixes struct {
	Prefix string `xml:"Prefix"`
}

func iso(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000Z") }

func writeXML(w http.ResponseWriter, status int, body any) {
	w.Header().Set(headerContentType, "application/xml")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(xml.Header))
	_ = xml.NewEncoder(w).Encode(body)
}

// writeError answers in S3's XML. Whatever is not an S3 error is the gateway's
// own fault and says nothing about it.
func writeError(w http.ResponseWriter, r *http.Request, err error) {
	var s3err *sigv4.Error
	if !errors.As(err, &s3err) {
		s3err = unavailable()
	}
	if s3err.Status == http.StatusServiceUnavailable && s3err.Code == codeSlowDown {
		w.Header().Set("Retry-After", "5")
	}
	writeXML(w, s3err.Status, errorBody{
		Code: s3err.Code, Message: s3err.Message, Resource: r.URL.Path, RequestID: w.Header().Get("X-Amz-Request-Id"),
	})
}

func urlEncodeIf(enabled bool, value string) string {
	if !enabled || value == "" {
		return value
	}
	return url.QueryEscape(value)
}
