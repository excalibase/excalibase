package s3gateway_test

import (
	"bytes"
	"context"
	"net/http"
	"regexp"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

func (g *rig) multipartCall(t *testing.T, method, path string, headers map[string]string, body []byte) (int, string) {
	t.Helper()
	return g.do(t, method, rawPut{path: path, keyID: rwdKeyID, secret: rwdSecret, payloadHash: unsignedPayload, headers: headers, body: bytes.NewReader(body), length: int64(len(body))})
}

func TestMultipartStartRefusesAPutThatWouldBeSomethingElse(t *testing.T) {
	g := newRig(t)
	g.seed()
	for _, header := range []string{"X-Amz-Copy-Source", "If-None-Match", "If-Match"} {
		status, raw := g.multipartCall(t, http.MethodPost, "/photos/x.bin?uploads", map[string]string{header: "*"}, nil)
		if status != http.StatusNotImplemented || !strings.Contains(raw, "NotImplemented") {
			t.Errorf("%s: %d %s", header, status, raw)
		}
	}
	if g.world.openUploads() != 0 {
		t.Fatalf("a refused start opened %d uploads", g.world.openUploads())
	}
}

func TestAPartIsRefusedForABadNumberACopyOrAnUnknownUpload(t *testing.T) {
	g := newRig(t)
	g.seed()
	client := g.client(rwdKeyID, rwdSecret)
	id, _ := startUpload(t, client, "photos", "p.bin", []byte("one"))
	for name, c := range map[string]struct {
		query   string
		headers map[string]string
		status  int
		code    string
	}{
		"number zero":          {"partNumber=0&uploadId=" + id, nil, http.StatusBadRequest, "InvalidArgument"},
		"number past the cap":  {"partNumber=10001&uploadId=" + id, nil, http.StatusBadRequest, "InvalidArgument"},
		"number not a number":  {"partNumber=x&uploadId=" + id, nil, http.StatusBadRequest, "InvalidArgument"},
		"a copy of another":    {"partNumber=2&uploadId=" + id, map[string]string{"X-Amz-Copy-Source": "/photos/a.txt"}, http.StatusNotImplemented, "NotImplemented"},
		"an id nobody started": {"partNumber=2&uploadId=forged", nil, http.StatusNotFound, "NoSuchUpload"},
	} {
		status, raw := g.multipartCall(t, http.MethodPut, "/photos/p.bin?"+c.query, c.headers, []byte("two"))
		if status != c.status || !strings.Contains(raw, c.code) {
			t.Errorf("%s: %d %s", name, status, raw)
		}
	}
	if parts := g.world.partsOf("upl_mp1"); parts != 1 {
		t.Fatalf("a refused part reached the store: %d parts", parts)
	}
}

func TestACompleteWithoutPartsOrWithBrokenXMLOrTooLargeRecordsNothing(t *testing.T) {
	g := newRig(t)
	g.seed()
	client := g.client(rwdKeyID, rwdSecret)
	id, _ := startUpload(t, client, "photos", "c.bin", []byte("one"))
	path := "/photos/c.bin?uploadId=" + id
	for name, body := range map[string]string{
		"an empty body":     "",
		"not xml":           "{nope",
		"no parts listed":   "<CompleteMultipartUpload></CompleteMultipartUpload>",
		"the wrong element": "<Delete><Part><PartNumber>1</PartNumber></Part></Delete>",
	} {
		status, raw := g.multipartCall(t, http.MethodPost, path, nil, []byte(body))
		if status != http.StatusBadRequest || !strings.Contains(raw, "MalformedXML") {
			t.Errorf("%s: %d %s", name, status, raw)
		}
	}
	big := bytes.Repeat([]byte(" "), 4<<20+1)
	if status, raw := g.multipartCall(t, http.MethodPost, path, nil, big); status != http.StatusBadRequest || !strings.Contains(raw, "too large") {
		t.Errorf("a body over the limit: %d %.80s", status, raw)
	}
	if stored(t, g, "proj-1", "photos", "c.bin") != nil {
		t.Fatal("a refused complete recorded an object")
	}
}

func TestAbortAndListOfAnUploadNobodyStartedAreNoSuchUpload(t *testing.T) {
	g := newRig(t)
	g.seed()
	client := g.client(rwdKeyID, rwdSecret)
	ctx := context.Background()
	_, err := client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: aws.String("photos"), Key: aws.String("x.bin"), UploadId: aws.String("forged")})
	if errorCode(t, err) != "NoSuchUpload" {
		t.Errorf("abort: %v", err)
	}
	_, err = client.ListParts(ctx, &s3.ListPartsInput{Bucket: aws.String("photos"), Key: aws.String("x.bin"), UploadId: aws.String("forged")})
	if errorCode(t, err) != "NoSuchUpload" {
		t.Errorf("list: %v", err)
	}
}

var requestIDTag = regexp.MustCompile(`<RequestId>[^<]*</RequestId>`)

// Another key's upload id and one nobody started answer the same bytes, apart
// from the request id, so a key cannot tell which uploads exist.
func TestAnotherKeysUploadIdAndAMadeUpOneAnswerTheSameBytes(t *testing.T) {
	g := newRig(t)
	g.seed()
	id, _ := startUpload(t, g.client(allKeyID, allSecret), "photos", "theirs.bin", []byte("x"))
	ask := func(upload string) (int, string) {
		return g.multipartCall(t, http.MethodPut, "/photos/theirs.bin?partNumber=1&uploadId="+upload, nil, []byte("two"))
	}
	otherStatus, other := ask(id)
	madeStatus, made := ask("made-up")
	if otherStatus != http.StatusNotFound || madeStatus != otherStatus || !strings.Contains(other, "NoSuchUpload") {
		t.Fatalf("%d %s / %d %s", otherStatus, other, madeStatus, made)
	}
	if requestIDTag.ReplaceAllString(other, "") != requestIDTag.ReplaceAllString(made, "") {
		t.Fatalf("the answers differ:\n%s\n%s", other, made)
	}
}
