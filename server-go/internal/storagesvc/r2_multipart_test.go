package storagesvc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

const (
	mpStoreKey   = "projects/proj-abc/buckets/bkt-1/stage"
	mpXMLHeader  = `<?xml version="1.0" encoding="UTF-8"?>`
	mpS3Namespce = ` xmlns="http://s3.amazonaws.com/doc/2006-03-01/"`
)

func s3Error(w http.ResponseWriter, status int, code string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `%s<Error><Code>%s</Code><Message>store said %s</Message></Error>`, mpXMLHeader, code, code)
}

func TestR2Multipart_CreateStartsAnUploadOnTheProjectsStoreKeyWithItsContentType(t *testing.T) {
	var path, contentType, method string
	c := newStubbedR2(t, func(w http.ResponseWriter, r *http.Request) {
		path, contentType, method = r.URL.Path, r.Header.Get("Content-Type"), r.Method
		_, _ = fmt.Fprintf(w, `%s<InitiateMultipartUploadResult%s><UploadId>up-9</UploadId></InitiateMultipartUploadResult>`, mpXMLHeader, mpS3Namespce)
	})
	id, err := c.CreateMultipartUpload(context.Background(), testProjABC, "bkt-1", "stage", "image/png")
	if err != nil || id != "up-9" {
		t.Fatalf("%q %v", id, err)
	}
	if method != http.MethodPost || !strings.HasSuffix(path, "/"+testPlatformBucket+"/"+mpStoreKey) || contentType != "image/png" {
		t.Fatalf("%s %s %q", method, path, contentType)
	}
	if _, err := c.CreateMultipartUpload(context.Background(), testProjABC, "bkt-1", "../escape", "x"); err == nil {
		t.Fatal("a traversing key must not start an upload")
	}
}

func TestR2Multipart_FaultsKeepTheirMeaning(t *testing.T) {
	cases := []struct {
		code   string
		status int
		check  func(error) bool
	}{
		{"NoSuchUpload", http.StatusNotFound, func(err error) bool { return errors.Is(err, ErrNoSuchUpload) }},
		{"InvalidPart", http.StatusBadRequest, isValidation},
		{"InvalidPartOrder", http.StatusBadRequest, isValidation},
		{"EntityTooSmall", http.StatusBadRequest, isValidation},
		{"AccessDenied", http.StatusForbidden, func(err error) bool { return err != nil && !isValidation(err) && !errors.Is(err, ErrNoSuchUpload) }},
	}
	for _, c := range cases {
		t.Run(c.code, func(t *testing.T) {
			client := newStubbedR2(t, func(w http.ResponseWriter, _ *http.Request) { s3Error(w, c.status, c.code) })
			ctx := context.Background()
			_, createErr := client.CreateMultipartUpload(ctx, testProjABC, "bkt-1", "stage", "x")
			completeErr := client.CompleteMultipartUpload(ctx, testProjABC, "bkt-1", "stage", "up-9", []MultipartPart{{Number: 1, ETag: "a"}})
			abortErr := client.AbortMultipartUpload(ctx, testProjABC, "bkt-1", "stage", "up-9")
			_, _, listErr := client.ListMultipartParts(ctx, testProjABC, "bkt-1", "stage", "up-9", 0, 10)
			_, openErr := client.ListOpenMultipartUploads(ctx, testProjABC, UploadWindow{}, 10)
			for name, err := range map[string]error{"create": createErr, "complete": completeErr, "abort": abortErr, "list": listErr, "open": openErr} {
				if !c.check(err) {
					t.Errorf("%s with %s: %v", name, c.code, err)
				}
			}
		})
	}
}

func isValidation(err error) bool {
	var invalid *ValidationError
	return errors.As(err, &invalid)
}

func TestR2Multipart_CompleteSendsThePartsInTheOrderGiven(t *testing.T) {
	var body, query string
	c := newStubbedR2(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body, query = string(raw), r.URL.RawQuery
		_, _ = fmt.Fprintf(w, `%s<CompleteMultipartUploadResult%s><ETag>"j"</ETag></CompleteMultipartUploadResult>`, mpXMLHeader, mpS3Namespce)
	})
	err := c.CompleteMultipartUpload(context.Background(), testProjABC, "bkt-1", "stage", "up-9", []MultipartPart{{Number: 1, ETag: `"a"`}, {Number: 2, ETag: `"b"`}})
	if err != nil {
		t.Fatal(err)
	}
	first, second := strings.Index(body, "&#34;a&#34;"), strings.Index(body, "&#34;b&#34;")
	if !strings.Contains(query, "uploadId=up-9") || first < 0 || second < first || !strings.Contains(body, "<PartNumber>2</PartNumber>") {
		t.Fatalf("%s %s", query, body)
	}
	if err := c.CompleteMultipartUpload(context.Background(), testProjABC, "bkt-1", "../x", "up-9", nil); err == nil {
		t.Fatal("a traversing key must not be completed")
	}
}

func TestR2Multipart_AbortDeletesTheUploadByItsId(t *testing.T) {
	var method, query string
	c := newStubbedR2(t, func(w http.ResponseWriter, r *http.Request) {
		method, query = r.Method, r.URL.RawQuery
		w.WriteHeader(http.StatusNoContent)
	})
	if err := c.AbortMultipartUpload(context.Background(), testProjABC, "bkt-1", "stage", "up-9"); err != nil {
		t.Fatal(err)
	}
	if method != http.MethodDelete || !strings.Contains(query, "uploadId=up-9") {
		t.Fatalf("%s %s", method, query)
	}
	if err := c.AbortMultipartUpload(context.Background(), testProjABC, "bkt-1", "../x", "up-9"); err == nil {
		t.Fatal("a traversing key must not be aborted")
	}
}

func TestR2Multipart_ListPartsReadsAPageAfterTheMarker(t *testing.T) {
	var query url.Values
	c := newStubbedR2(t, func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.Query()
		_, _ = fmt.Fprintf(w, `%s<ListPartsResult%s><IsTruncated>true</IsTruncated>
<Part><PartNumber>4</PartNumber><ETag>"e4"</ETag><Size>7</Size><LastModified>2023-11-14T22:13:20Z</LastModified></Part>
<Part><PartNumber>5</PartNumber><ETag>"e5"</ETag><Size>8</Size></Part></ListPartsResult>`, mpXMLHeader, mpS3Namespce)
	})
	parts, more, err := c.ListMultipartParts(context.Background(), testProjABC, "bkt-1", "stage", "up-9", 3, 2)
	if err != nil || !more || len(parts) != 2 {
		t.Fatalf("%v %v %v", parts, more, err)
	}
	if query.Get("part-number-marker") != "3" || query.Get("max-parts") != "2" || query.Get("uploadId") != "up-9" {
		t.Fatalf("%v", query)
	}
	if p := parts[0]; p.Number != 4 || p.ETag != `"e4"` || p.Size != 7 || p.LastModified.Unix() != 1_700_000_000 {
		t.Fatalf("%+v", p)
	}
	if _, _, err := c.ListMultipartParts(context.Background(), testProjABC, "bkt-1", "../x", "up-9", 0, 1); err == nil {
		t.Fatal("a traversing key must not be listed")
	}
}

func TestR2Multipart_PartLinkIsSignedForTheInternalEndpointAndPinsTheLength(t *testing.T) {
	c, err := NewR2Client(R2Config{
		AccessKeyID: "k", SecretAccessKey: "s", Bucket: testPlatformBucket,
		Endpoint: "https://files.example.test:8443", InternalEndpoint: "http://store.internal:9000",
	})
	if err != nil {
		t.Fatal(err)
	}
	link, err := c.InternalSignedPartURL(context.Background(), testProjABC, "bkt-1", PartLink{Key: "stage", UploadID: "up-9", Number: 3, Size: 5242880}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(link)
	if err != nil || parsed.Host != "store.internal:9000" || !strings.HasSuffix(parsed.Path, mpStoreKey) {
		t.Fatalf("%q %v", link, err)
	}
	q := parsed.Query()
	if q.Get("partNumber") != "3" || q.Get("uploadId") != "up-9" || q.Get("X-Amz-Expires") != "60" || !strings.Contains(q.Get("X-Amz-SignedHeaders"), "content-length") {
		t.Fatalf("%v", q)
	}
	if _, err := c.InternalSignedPartURL(context.Background(), testProjABC, "bkt-1", PartLink{Key: "../x", UploadID: "u", Number: 1, Size: 1}, time.Minute); err == nil {
		t.Fatal("a traversing key must not be signed")
	}
}

func TestR2Multipart_ListOpenKeepsOnlyGatewayUploadsInsideTheWindowUpToTheLimitAcrossPages(t *testing.T) {
	staged := "projects/proj-abc/buckets/bkt-1/" + stagingObjectKey(multipartStagingPrefix+"_")
	upload := func(key, id, at string) string {
		return fmt.Sprintf("<Upload><Key>%s</Key><UploadId>%s</UploadId><Initiated>%s</Initiated></Upload>", key, id, at)
	}
	var markers []string
	c := newStubbedR2(t, func(w http.ResponseWriter, r *http.Request) {
		markers = append(markers, r.URL.Query().Get("key-marker")+"|"+r.URL.Query().Get("prefix"))
		if r.URL.Query().Get("key-marker") == "" {
			_, _ = fmt.Fprintf(w, `%s<ListMultipartUploadsResult%s><IsTruncated>true</IsTruncated><NextKeyMarker>k</NextKeyMarker><NextUploadIdMarker>u</NextUploadIdMarker>%s%s%s</ListMultipartUploadsResult>`,
				mpXMLHeader, mpS3Namespce,
				upload(staged+"a", "old", "2023-11-14T00:00:00Z"),
				upload("projects/proj-abc/buckets/bkt-1/resumable_x", "tus", "2023-11-14T12:00:00Z"),
				upload("noslash", "bad", "2023-11-14T12:00:00Z"))
			return
		}
		_, _ = fmt.Fprintf(w, `%s<ListMultipartUploadsResult%s><IsTruncated>false</IsTruncated>%s%s</ListMultipartUploadsResult>`,
			mpXMLHeader, mpS3Namespce, upload(staged+"b", "mid", "2023-11-14T12:00:00Z"), upload(staged+"c", "new", "2023-11-14T20:00:00Z"))
	})
	window := UploadWindow{StartedAfter: time.Date(2023, 11, 14, 6, 0, 0, 0, time.UTC), StartedBefore: time.Date(2023, 11, 14, 18, 0, 0, 0, time.UTC)}
	open, err := c.ListOpenMultipartUploads(context.Background(), testProjABC, window, 10)
	if err != nil || len(open) != 1 || open[0].UploadID != "mid" || open[0].BucketID != "bkt-1" || open[0].ProjectID != testProjABC {
		t.Fatalf("%+v %v", open, err)
	}
	if len(markers) != 2 || markers[1] != "k|projects/proj-abc/buckets/" {
		t.Fatalf("the second page was not asked for after the marker: %v", markers)
	}
	all, err := c.ListOpenMultipartUploads(context.Background(), testProjABC, UploadWindow{}, 2)
	if err != nil || len(all) != 2 {
		t.Fatalf("the limit of 2 gave %+v %v", all, err)
	}
	if _, err := c.ListOpenMultipartUploads(context.Background(), "", UploadWindow{}, 1); err == nil {
		t.Fatal("a listing without a project would span every project")
	}
}

func TestUploadWindow_BoundsAreExclusiveAndAZeroBoundIsOpen(t *testing.T) {
	at := time.Unix(1000, 0)
	cases := map[string]struct {
		window UploadWindow
		want   bool
	}{
		"open":              {UploadWindow{}, true},
		"after the start":   {UploadWindow{StartedAfter: at.Add(-time.Second)}, true},
		"on the start":      {UploadWindow{StartedAfter: at}, false},
		"before the end":    {UploadWindow{StartedBefore: at.Add(time.Second)}, true},
		"on the end":        {UploadWindow{StartedBefore: at}, false},
		"inside both":       {UploadWindow{StartedAfter: at.Add(-time.Second), StartedBefore: at.Add(time.Second)}, true},
		"past the end only": {UploadWindow{StartedAfter: at.Add(-2 * time.Second), StartedBefore: at.Add(-time.Second)}, false},
	}
	for name, c := range cases {
		if got := c.window.holds(at); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}
