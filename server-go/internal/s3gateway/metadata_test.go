package s3gateway_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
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

// Metadata given at CreateMultipartUpload is stored with the joined object and comes back on HEAD and GET, as it does
// for a single put (EXC-1154).
func TestMultipartUpload_MetadataGivenAtCreateComesBackOnHeadAndGet(t *testing.T) {
	g := newRig(t)
	g.seed()
	ctx := context.Background()
	client := g.client(rwdKeyID, rwdSecret)
	created, err := client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
		Bucket: aws.String("photos"), Key: aws.String("big.bin"), Metadata: map[string]string{"color": "blue", "Mixed-Case": "Value"},
	})
	if err != nil {
		t.Fatal(err)
	}
	body := randomBytes(1<<20 + 3)
	part, err := client.UploadPart(ctx, &s3.UploadPartInput{Bucket: aws.String("photos"), Key: aws.String("big.bin"), UploadId: created.UploadId, PartNumber: aws.Int32(1), Body: bytes.NewReader(body)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: aws.String("photos"), Key: aws.String("big.bin"), UploadId: created.UploadId,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: []types.CompletedPart{{PartNumber: aws.Int32(1), ETag: part.ETag}}}}); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"color": "blue", "mixed-case": "Value"}
	head, err := client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("photos"), Key: aws.String("big.bin")})
	if err != nil || !sameMetadata(head.Metadata, want) {
		t.Fatalf("head: %v, %v", head, err)
	}
	got, err := client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("photos"), Key: aws.String("big.bin")})
	if err != nil || !sameMetadata(got.Metadata, want) {
		t.Fatalf("get: %v, %v", got, err)
	}
	_ = got.Body.Close()
}

// Metadata at S3's limit makes the longest upload id; every later call still carries it and the upload completes.
func TestMultipartUpload_MetadataAtTheLimitTravelsOnEveryCall(t *testing.T) {
	g := newRig(t)
	g.seed()
	ctx := context.Background()
	client := g.client(rwdKeyID, rwdSecret)
	value := strings.Repeat("v", wire.MaxUserMetadataBytes-len("note"))
	created, err := client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{Bucket: aws.String("photos"), Key: aws.String("max.bin"), Metadata: map[string]string{"note": value}})
	if err != nil {
		t.Fatal(err)
	}
	part, err := client.UploadPart(ctx, &s3.UploadPartInput{Bucket: aws.String("photos"), Key: aws.String("max.bin"), UploadId: created.UploadId, PartNumber: aws.Int32(1), Body: strings.NewReader("data")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.ListParts(ctx, &s3.ListPartsInput{Bucket: aws.String("photos"), Key: aws.String("max.bin"), UploadId: created.UploadId}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{Bucket: aws.String("photos"), Key: aws.String("max.bin"), UploadId: created.UploadId,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: []types.CompletedPart{{PartNumber: aws.Int32(1), ETag: part.ETag}}}}); err != nil {
		t.Fatal(err)
	}
	head, err := client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String("photos"), Key: aws.String("max.bin")})
	if err != nil || head.Metadata["note"] != value {
		t.Fatalf("head: %v, %v", len(head.Metadata["note"]), err)
	}
	t.Logf("upload id length at the limit: %d bytes", len(aws.ToString(created.UploadId)))
}

// Over S3's limit is refused when the upload starts, with the error a put gets, and no upload is begun.
func TestCreateMultipartUpload_MetadataOverTwoKilobytesIsRefusedAtCreate(t *testing.T) {
	g := newRig(t)
	g.seed()
	_, err := g.client(rwdKeyID, rwdSecret).CreateMultipartUpload(context.Background(), &s3.CreateMultipartUploadInput{
		Bucket: aws.String("photos"), Key: aws.String("big.bin"), Metadata: map[string]string{"k": strings.Repeat("v", wire.MaxUserMetadataBytes)},
	})
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) || apiErr.ErrorCode() != "MetadataTooLarge" {
		t.Fatalf("got %v, want MetadataTooLarge", err)
	}
	g.world.mu.Lock()
	defer g.world.mu.Unlock()
	if g.world.uploads != 0 {
		t.Fatalf("a refused create began %d uploads", g.world.uploads)
	}
}

// A metadata header added after signing is refused at CreateMultipartUpload too, and no upload is begun.
func TestCreateMultipartUpload_AnUnsignedMetadataHeaderIsRefused(t *testing.T) {
	g := newRig(t)
	g.seed()
	req := rawPut{
		path: "/photos/unsigned.bin?uploads", keyID: rwdKeyID, secret: rwdSecret, payloadHash: unsignedPayload,
		unsigned: map[string]string{"X-Amz-Meta-Added": "on-the-way"}, body: strings.NewReader(""), length: 0,
	}
	if status, raw := g.do(t, http.MethodPost, req); status != http.StatusForbidden || !strings.Contains(raw, "AccessDenied") {
		t.Fatalf("%d %s", status, raw)
	}
	g.world.mu.Lock()
	began := g.world.uploads
	g.world.mu.Unlock()
	if began != 0 {
		t.Fatalf("an unsigned metadata header began %d uploads", began)
	}
	// Control: the same request with the header signed begins one.
	req.unsigned, req.headers = nil, map[string]string{"X-Amz-Meta-Added": "signed"}
	req.body = strings.NewReader("")
	if status, raw := g.do(t, http.MethodPost, req); status != http.StatusOK {
		t.Fatalf("control: %d %s", status, raw)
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
