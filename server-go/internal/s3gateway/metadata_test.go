package s3gateway_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/wire"
)

// x-amz-meta-* headers sent with a put come back on GET and HEAD, names in lowercase, as S3 returns them (AWS S3
// user guide, "Working with object metadata"; EXC-1106).
func TestPutObject_UserMetadataComesBackOnHeadAndGet(t *testing.T) {
	g := newRig(t)
	g.seed()
	ctx := context.Background()
	client := g.client(rwdKeyID, rwdSecret)
	_, err := client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String("photos"), Key: aws.String("meta.txt"), Body: strings.NewReader("hello\n"),
		Metadata: map[string]string{"color": "blue", "Mixed-Case": "Value"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"color": "blue", "mixed-case": "Value"}
	head, err := client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("photos"), Key: aws.String("meta.txt")})
	if err != nil || !sameMetadata(head.Metadata, want) {
		t.Fatalf("head: %v, %v", head.Metadata, err)
	}
	got, err := client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("photos"), Key: aws.String("meta.txt")})
	if err != nil {
		t.Fatal(err)
	}
	defer got.Body.Close()
	if body, _ := io.ReadAll(got.Body); string(body) != "hello\n" || !sameMetadata(got.Metadata, want) {
		t.Fatalf("get: %q, %v", body, got.Metadata)
	}
}

// A put replaces the object's metadata with its own, and one that sends none clears it.
func TestPutObject_APutReplacesTheMetadataOfTheKey(t *testing.T) {
	g := newRig(t)
	g.seed()
	ctx := context.Background()
	client := g.client(rwdKeyID, rwdSecret)
	put := func(metadata map[string]string) {
		t.Helper()
		if _, err := client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("photos"), Key: aws.String("m.txt"), Body: strings.NewReader("x"), Metadata: metadata}); err != nil {
			t.Fatal(err)
		}
	}
	head := func() map[string]string {
		t.Helper()
		out, err := client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("photos"), Key: aws.String("m.txt")})
		if err != nil {
			t.Fatal(err)
		}
		return out.Metadata
	}
	put(map[string]string{"a": "1"})
	put(map[string]string{"b": "2"})
	if got := head(); !sameMetadata(got, map[string]string{"b": "2"}) {
		t.Fatalf("the second put must replace the first's metadata: %v", got)
	}
	put(nil)
	if got := head(); len(got) != 0 {
		t.Fatalf("a put with no metadata must leave none: %v", got)
	}
}

// Over 2 KB is refused as S3 refuses it, before any byte is staged.
func TestPutObject_MetadataOverTwoKilobytesIsRefusedAndNothingIsStaged(t *testing.T) {
	g := newRig(t)
	g.seed()
	_, err := g.client(rwdKeyID, rwdSecret).PutObject(context.Background(), &s3.PutObjectInput{
		Bucket: aws.String("photos"), Key: aws.String("big-meta.txt"), Body: strings.NewReader("x"),
		Metadata: map[string]string{"k": strings.Repeat("v", wire.MaxUserMetadataBytes)},
	})
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) || apiErr.ErrorCode() != "MetadataTooLarge" {
		t.Fatalf("got %v, want MetadataTooLarge", err)
	}
	if _, ok := g.world.body("proj-1", "photos", "big-meta.txt"); ok || g.world.stageHits != 0 || g.world.stagedCount() != 0 {
		t.Fatalf("a refused put reached the store: hits=%d staged=%d", g.world.stageHits, g.world.stagedCount())
	}
}

// A value that is not ASCII comes back RFC 2047 encoded, as S3 returns it.
func TestHeadObject_NonASCIIMetadataIsReturnedRFC2047Encoded(t *testing.T) {
	g := newRig(t)
	g.seed()
	ctx := context.Background()
	client := g.client(rwdKeyID, rwdSecret)
	if _, err := client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("photos"), Key: aws.String("utf.txt"), Body: strings.NewReader("x"), Metadata: map[string]string{"city": "Hà Nội"}}); err != nil {
		t.Fatal(err)
	}
	out, err := client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("photos"), Key: aws.String("utf.txt")})
	if err != nil {
		t.Fatal(err)
	}
	if got := out.Metadata["city"]; !strings.HasPrefix(got, "=?UTF-8?") {
		t.Fatalf("a non-ASCII value must come back RFC 2047 encoded, got %q", got)
	}
	stat, err := g.world.S3Stat(ctx, "proj-1", "photos", "utf.txt")
	if err != nil || stat.UserMetadata["city"] != "Hà Nội" {
		t.Fatalf("the object keeps the decoded value: %v, %v", stat, err)
	}
}

// S3 insists every x-amz-* header is signed; one added after signing is refused and nothing is stored.
func TestPutObject_AnUnsignedMetadataHeaderIsRefused(t *testing.T) {
	g := newRig(t)
	g.seed()
	req := rawPut{
		path: "/photos/unsigned.txt", keyID: rwdKeyID, secret: rwdSecret, payloadHash: unsignedPayload,
		unsigned: map[string]string{"X-Amz-Meta-Added": "on-the-way"}, body: strings.NewReader("x"), length: 1,
	}
	if status, raw := g.do(t, http.MethodPut, req); status != http.StatusForbidden || !strings.Contains(raw, "AccessDenied") {
		t.Fatalf("%d %s", status, raw)
	}
	if _, ok := g.world.body("proj-1", "photos", "unsigned.txt"); ok || g.world.stageHits != 0 {
		t.Fatal("an unsigned metadata header reached the store")
	}
	// Control: the same put with the header signed is stored.
	req.unsigned, req.headers = nil, map[string]string{"X-Amz-Meta-Added": "signed"}
	req.body = strings.NewReader("x")
	if status, raw := g.do(t, http.MethodPut, req); status != http.StatusOK {
		t.Fatalf("control: %d %s", status, raw)
	}
}

// A multipart upload carries its metadata in a way this change does not, so it is refused rather than stored
// without it.
func TestCreateMultipartUpload_WithMetadataIsNotImplementedRatherThanDropped(t *testing.T) {
	g := newRig(t)
	g.seed()
	_, err := g.client(rwdKeyID, rwdSecret).CreateMultipartUpload(context.Background(), &s3.CreateMultipartUploadInput{
		Bucket: aws.String("photos"), Key: aws.String("big.bin"), Metadata: map[string]string{"color": "blue"},
	})
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) || apiErr.ErrorCode() != "NotImplemented" {
		t.Fatalf("got %v, want NotImplemented", err)
	}
}

func sameMetadata(got, want map[string]string) bool {
	if len(got) != len(want) {
		return false
	}
	for k, v := range want {
		if got[k] != v {
			return false
		}
	}
	return true
}

// The same metadata name sent twice is one entry, its values joined with a comma (AWS S3 user guide).
func TestPutObject_RepeatedMetadataHeadersAreJoinedWithAComma(t *testing.T) {
	g := newRig(t)
	g.seed()
	status, raw := g.do(t, http.MethodPut, rawPut{
		path: "/photos/dup.txt", keyID: rwdKeyID, secret: rwdSecret, payloadHash: unsignedPayload,
		repeated: map[string][]string{"X-Amz-Meta-Tag": {"one", "two"}}, body: strings.NewReader("x"), length: 1,
	})
	if status != http.StatusOK {
		t.Fatalf("%d %s", status, raw)
	}
	out, err := g.client(rwdKeyID, rwdSecret).HeadObject(context.Background(), &s3.HeadObjectInput{Bucket: aws.String("photos"), Key: aws.String("dup.txt")})
	if err != nil || out.Metadata["tag"] != "one,two" {
		t.Fatalf("%v, %v", out, err)
	}
}
