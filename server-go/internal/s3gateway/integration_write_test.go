//go:build integration

package s3gateway_test

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"io"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/excalibase/provisioning-poc/internal/s3keys"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

func (e *itEnv) writer() *s3.Client {
	client, _ := e.issue(s3keys.Permissions{Read: true, Write: true, Delete: true})
	return client
}

// User metadata goes through the real gateway, control plane and catalogue: kept, returned on HEAD and GET, replaced
// by the next put (EXC-1106).
func (e *itEnv) putMetadata(t *testing.T) {
	client := e.writer()
	_, err := client.PutObject(e.ctx, &s3.PutObjectInput{Bucket: aws.String("backups"), Key: aws.String("put/meta.txt"), Body: bytes.NewReader([]byte("hello\n")),
		Metadata: map[string]string{"color": "blue", "Owner": "ops"}})
	if err != nil {
		t.Fatal(err)
	}
	head, err := client.HeadObject(e.ctx, &s3.HeadObjectInput{Bucket: aws.String("backups"), Key: aws.String("put/meta.txt")})
	if err != nil || head.Metadata["color"] != "blue" || head.Metadata["owner"] != "ops" || len(head.Metadata) != 2 {
		t.Fatalf("head metadata = %v, %v", head, err)
	}
	object, err := client.GetObject(e.ctx, &s3.GetObjectInput{Bucket: aws.String("backups"), Key: aws.String("put/meta.txt")})
	if err != nil || object.Metadata["color"] != "blue" {
		t.Fatalf("get metadata = %v, %v", object, err)
	}
	_ = object.Body.Close()
	if _, err := client.PutObject(e.ctx, &s3.PutObjectInput{Bucket: aws.String("backups"), Key: aws.String("put/meta.txt"), Body: bytes.NewReader([]byte("again\n"))}); err != nil {
		t.Fatal(err)
	}
	head, err = client.HeadObject(e.ctx, &s3.HeadObjectInput{Bucket: aws.String("backups"), Key: aws.String("put/meta.txt")})
	if err != nil || len(head.Metadata) != 0 {
		t.Fatalf("a put with no metadata must clear it: %v, %v", head, err)
	}
}

func (e *itEnv) putRoundTrip(t *testing.T) {
	client := e.writer()
	payload := make([]byte, 9<<20+3)
	_, _ = rand.Read(payload)
	out, err := client.PutObject(e.ctx, &s3.PutObjectInput{Bucket: aws.String("backups"), Key: aws.String("put/big.bin"), Body: bytes.NewReader(payload), ContentType: aws.String("application/octet-stream")})
	if err != nil || aws.ToString(out.ETag) == "" {
		t.Fatalf("PutObject = %v, %v", out, err)
	}
	row, err := e.svc.S3Stat(e.ctx, "proj-it", "backups", "put/big.bin")
	if err != nil || row.Size != int64(len(payload)) {
		t.Fatalf("catalogue row = %+v, %v", row, err)
	}
	object, err := client.GetObject(e.ctx, &s3.GetObjectInput{Bucket: aws.String("backups"), Key: aws.String("put/big.bin")})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(object.Body)
	if sha256.Sum256(got) != sha256.Sum256(payload) {
		t.Fatalf("read back %d bytes that differ from the %d put", len(got), len(payload))
	}
	staged, err := e.r2.ListKeysWithPrefix(e.ctx, "projects/proj-it/buckets/", 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range staged {
		if bytes.Contains([]byte(name), []byte(".staging/")) {
			t.Errorf("staging bytes left behind: %s", name)
		}
	}
}

// An empty file goes through the real signer and a real store: the staged
// object has zero bytes, the catalogue row says size 0, and it lists, reads,
// heads and deletes like any other.
func (e *itEnv) putEmpty(t *testing.T) {
	client := e.writer()
	out, err := client.PutObject(e.ctx, &s3.PutObjectInput{Bucket: aws.String("backups"), Key: aws.String("put/empty.txt"), Body: bytes.NewReader(nil), ContentType: aws.String("text/plain")})
	if err != nil || aws.ToString(out.ETag) == "" {
		t.Fatalf("PutObject of an empty object = %v, %v", out, err)
	}
	row, err := e.svc.S3Stat(e.ctx, "proj-it", "backups", "put/empty.txt")
	if err != nil || row.Size != 0 {
		t.Fatalf("catalogue row = %+v, %v", row, err)
	}
	head, err := client.HeadObject(e.ctx, &s3.HeadObjectInput{Bucket: aws.String("backups"), Key: aws.String("put/empty.txt")})
	if err != nil || aws.ToInt64(head.ContentLength) != 0 {
		t.Fatalf("HeadObject = %+v, %v", head, err)
	}
	object, err := client.GetObject(e.ctx, &s3.GetObjectInput{Bucket: aws.String("backups"), Key: aws.String("put/empty.txt")})
	if err != nil {
		t.Fatal(err)
	}
	defer object.Body.Close()
	if got, _ := io.ReadAll(object.Body); len(got) != 0 {
		t.Fatalf("read back %d bytes of an empty object", len(got))
	}
	listed, err := client.ListObjectsV2(e.ctx, &s3.ListObjectsV2Input{Bucket: aws.String("backups"), Prefix: aws.String("put/empty")})
	if err != nil || len(listed.Contents) != 1 || aws.ToInt64(listed.Contents[0].Size) != 0 {
		t.Fatalf("listing = %+v, %v", listed, err)
	}
	if _, err := client.DeleteObject(e.ctx, &s3.DeleteObjectInput{Bucket: aws.String("backups"), Key: aws.String("put/empty.txt")}); err != nil {
		t.Fatalf("deleting an empty object: %v", err)
	}
	if _, err := e.svc.S3Stat(e.ctx, "proj-it", "backups", "put/empty.txt"); err == nil {
		t.Fatal("the empty object's row survived its delete")
	}
}

func (e *itEnv) putLimits(t *testing.T) {
	if _, err := e.svc.CreateBucket(e.ctx, "proj-it", storagesvc.CreateBucketRequest{Name: "tiny", FileSizeLimit: 16}); err != nil {
		t.Fatal(err)
	}
	client := e.writer()
	_, err := client.PutObject(e.ctx, &s3.PutObjectInput{Bucket: aws.String("tiny"), Key: aws.String("big.txt"), Body: bytes.NewReader(make([]byte, 17))})
	if errorCode(t, err) != "EntityTooLarge" {
		t.Fatalf("over the bucket's cap: %v", err)
	}
	if _, err := client.PutObject(e.ctx, &s3.PutObjectInput{Bucket: aws.String("tiny"), Key: aws.String("ok.txt"), Body: bytes.NewReader(make([]byte, 16))}); err != nil {
		t.Fatalf("at the cap: %v", err)
	}
	if _, err := e.svc.S3Stat(e.ctx, "proj-it", "tiny", "big.txt"); err == nil {
		t.Fatal("a refused put was recorded")
	}
	_, err = e.reader.PutObject(e.ctx, &s3.PutObjectInput{Bucket: aws.String("backups"), Key: aws.String("w.txt"), Body: bytes.NewReader([]byte("x"))})
	if errorCode(t, err) != "AccessDenied" {
		t.Fatalf("read-only key: %v", err)
	}
	_, err = client.PutObject(e.ctx, &s3.PutObjectInput{Bucket: aws.String("theirs"), Key: aws.String("w.txt"), Body: bytes.NewReader([]byte("x"))})
	if errorCode(t, err) != "NoSuchBucket" {
		t.Fatalf("another project's bucket: %v", err)
	}
}

func (e *itEnv) deletes(t *testing.T) {
	client := e.writer()
	for _, name := range []string{"del/a.txt", "del/b.txt", "del/c.txt"} {
		if _, err := client.PutObject(e.ctx, &s3.PutObjectInput{Bucket: aws.String("backups"), Key: aws.String(name), Body: bytes.NewReader([]byte(name))}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := client.DeleteObject(e.ctx, &s3.DeleteObjectInput{Bucket: aws.String("backups"), Key: aws.String("del/a.txt")}); err != nil {
		t.Fatal(err)
	}
	out, err := client.DeleteObjects(e.ctx, &s3.DeleteObjectsInput{Bucket: aws.String("backups"), Delete: &types.Delete{Objects: []types.ObjectIdentifier{{Key: aws.String("del/b.txt")}, {Key: aws.String("del/c.txt")}}}})
	if err != nil || len(out.Deleted) != 2 || len(out.Errors) != 0 {
		t.Fatalf("DeleteObjects = %+v, %v", out, err)
	}
	bucket, _ := e.svc.Bucket(e.ctx, "proj-it", "backups")
	for _, name := range []string{"del/a.txt", "del/b.txt", "del/c.txt"} {
		if _, err := e.svc.S3Stat(e.ctx, "proj-it", "backups", name); err == nil {
			t.Errorf("%s still has a catalogue row", name)
		}
		if _, err := e.r2.HeadObject(e.ctx, "proj-it", bucket.ID, name); err == nil {
			t.Errorf("%s still has bytes in the store", name)
		}
	}
}

func (e *itEnv) multipart(t *testing.T) {
	client := e.writer()
	parts := [][]byte{make([]byte, 5<<20+1), make([]byte, 5<<20), make([]byte, 123)}
	for _, p := range parts {
		_, _ = rand.Read(p)
	}
	id, done := startUpload(t, client, "backups", "multi/big.bin", parts...)
	listed, err := client.ListParts(e.ctx, &s3.ListPartsInput{Bucket: aws.String("backups"), Key: aws.String("multi/big.bin"), UploadId: aws.String(id)})
	if err != nil || len(listed.Parts) != 3 {
		t.Fatalf("ListParts = %v, %v", listed, err)
	}
	if _, err := client.CompleteMultipartUpload(e.ctx, &s3.CompleteMultipartUploadInput{Bucket: aws.String("backups"), Key: aws.String("multi/big.bin"), UploadId: aws.String(id), MultipartUpload: &types.CompletedMultipartUpload{Parts: done}}); err != nil {
		t.Fatal(err)
	}
	want := bytes.Join(parts, nil)
	row, err := e.svc.S3Stat(e.ctx, "proj-it", "backups", "multi/big.bin")
	if err != nil || row.Size != int64(len(want)) {
		t.Fatalf("catalogue row = %+v, %v", row, err)
	}
	object, err := client.GetObject(e.ctx, &s3.GetObjectInput{Bucket: aws.String("backups"), Key: aws.String("multi/big.bin")})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(object.Body)
	if sha256.Sum256(got) != sha256.Sum256(want) {
		t.Fatalf("read back %d bytes that differ from the %d uploaded", len(got), len(want))
	}
}

// A multipart upload's metadata, given at CreateMultipartUpload, is stored by the real catalogue when the upload is
// completed and comes back on HEAD and GET; an upload of over 10 MiB in three parts is the usual
// client's shape (EXC-1154).
func (e *itEnv) multipartMetadata(t *testing.T) {
	client := e.writer()
	bucket, key := aws.String("backups"), aws.String("multi/meta.bin")
	metadata := map[string]string{"color": "blue", "Owner": "ops"}
	created, err := client.CreateMultipartUpload(e.ctx, &s3.CreateMultipartUploadInput{Bucket: bucket, Key: key, ContentType: aws.String("application/octet-stream"), Metadata: metadata})
	if err != nil {
		t.Fatal(err)
	}
	parts := [][]byte{make([]byte, 5<<20+1), make([]byte, 5<<20), make([]byte, 77)}
	var done []types.CompletedPart
	for i, p := range parts {
		_, _ = rand.Read(p)
		out, err := client.UploadPart(e.ctx, &s3.UploadPartInput{Bucket: bucket, Key: key, UploadId: created.UploadId, PartNumber: aws.Int32(int32(i + 1)), Body: bytes.NewReader(p)})
		if err != nil {
			t.Fatal(err)
		}
		done = append(done, types.CompletedPart{PartNumber: aws.Int32(int32(i + 1)), ETag: out.ETag})
	}
	if _, err := client.CompleteMultipartUpload(e.ctx, &s3.CompleteMultipartUploadInput{Bucket: bucket, Key: key, UploadId: created.UploadId, MultipartUpload: &types.CompletedMultipartUpload{Parts: done}}); err != nil {
		t.Fatal(err)
	}
	head, err := client.HeadObject(e.ctx, &s3.HeadObjectInput{Bucket: bucket, Key: key})
	if err != nil || head.Metadata["color"] != "blue" || head.Metadata["owner"] != "ops" || len(head.Metadata) != 2 {
		t.Fatalf("head metadata = %v, %v", head, err)
	}
	object, err := client.GetObject(e.ctx, &s3.GetObjectInput{Bucket: bucket, Key: key})
	if err != nil || object.Metadata["color"] != "blue" || object.Metadata["owner"] != "ops" {
		t.Fatalf("get metadata = %v, %v", object, err)
	}
	_ = object.Body.Close()
	// An upload with no metadata ends with none, and a later one over the same key replaces what was there.
	id, parts2 := startUpload(t, client, "backups", "multi/meta.bin", []byte("second"))
	if _, err := client.CompleteMultipartUpload(e.ctx, &s3.CompleteMultipartUploadInput{Bucket: bucket, Key: key, UploadId: aws.String(id), MultipartUpload: &types.CompletedMultipartUpload{Parts: parts2}}); err != nil {
		t.Fatal(err)
	}
	if head, err = client.HeadObject(e.ctx, &s3.HeadObjectInput{Bucket: bucket, Key: key}); err != nil || len(head.Metadata) != 0 {
		t.Fatalf("an upload with no metadata must leave none: %v, %v", head, err)
	}
}

// An aborted upload that carried metadata leaves nothing: no object, no open upload, and its id is gone.
func (e *itEnv) multipartMetadataAbortAndLimit(t *testing.T) {
	client := e.writer()
	bucket, key := aws.String("backups"), aws.String("multi/meta-aborted.bin")
	created, err := client.CreateMultipartUpload(e.ctx, &s3.CreateMultipartUploadInput{Bucket: bucket, Key: key, Metadata: map[string]string{"color": "red"}})
	if err != nil {
		t.Fatal(err)
	}
	out, err := client.UploadPart(e.ctx, &s3.UploadPartInput{Bucket: bucket, Key: key, UploadId: created.UploadId, PartNumber: aws.Int32(1), Body: bytes.NewReader([]byte("part"))})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.AbortMultipartUpload(e.ctx, &s3.AbortMultipartUploadInput{Bucket: bucket, Key: key, UploadId: created.UploadId}); err != nil {
		t.Fatal(err)
	}
	_, err = client.CompleteMultipartUpload(e.ctx, &s3.CompleteMultipartUploadInput{Bucket: bucket, Key: key, UploadId: created.UploadId,
		MultipartUpload: &types.CompletedMultipartUpload{Parts: []types.CompletedPart{{PartNumber: aws.Int32(1), ETag: out.ETag}}}})
	if errorCode(t, err) != "NoSuchUpload" {
		t.Fatalf("completing an aborted upload: %v", err)
	}
	if _, err := e.svc.S3Stat(e.ctx, "proj-it", "backups", "multi/meta-aborted.bin"); err == nil {
		t.Fatal("an aborted upload was recorded")
	}
	if open, err := e.r2.ListOpenMultipartUploads(e.ctx, "proj-it", storagesvc.UploadWindow{}, 10); err != nil || len(open) != 0 {
		t.Fatalf("open uploads after the abort = %+v, %v", open, err)
	}
	// Over the limit is refused at Create, with the error a put gets, and starts no upload.
	_, err = client.CreateMultipartUpload(e.ctx, &s3.CreateMultipartUploadInput{Bucket: bucket, Key: aws.String("multi/meta-over.bin"), Metadata: map[string]string{"k": strings.Repeat("v", 2048)}})
	if errorCode(t, err) != "MetadataTooLarge" {
		t.Fatalf("over-limit metadata at create: %v", err)
	}
	if open, err := e.r2.ListOpenMultipartUploads(e.ctx, "proj-it", storagesvc.UploadWindow{}, 10); err != nil || len(open) != 0 {
		t.Fatalf("open uploads after a refused create = %+v, %v", open, err)
	}
}

func (e *itEnv) multipartAbortAndIds(t *testing.T) {
	client := e.writer()
	id, done := startUpload(t, client, "backups", "multi/aborted.bin", []byte("one part"))
	stranger := e.writer()
	_, err := stranger.UploadPart(e.ctx, &s3.UploadPartInput{Bucket: aws.String("backups"), Key: aws.String("multi/aborted.bin"), UploadId: aws.String(id), PartNumber: aws.Int32(2), Body: bytes.NewReader([]byte("x"))})
	if errorCode(t, err) != "NoSuchUpload" {
		t.Fatalf("another key's part: %v", err)
	}
	if open, err := e.r2.ListOpenMultipartUploads(e.ctx, "proj-it", storagesvc.UploadWindow{}, 10); err != nil || len(open) == 0 || open[0].BucketID == "" || !strings.HasPrefix(open[0].Key, ".staging/") {
		t.Fatalf("open uploads while one is open = %+v, %v", open, err)
	}
	if _, err := client.AbortMultipartUpload(e.ctx, &s3.AbortMultipartUploadInput{Bucket: aws.String("backups"), Key: aws.String("multi/aborted.bin"), UploadId: aws.String(id)}); err != nil {
		t.Fatal(err)
	}
	_, err = client.CompleteMultipartUpload(e.ctx, &s3.CompleteMultipartUploadInput{Bucket: aws.String("backups"), Key: aws.String("multi/aborted.bin"), UploadId: aws.String(id), MultipartUpload: &types.CompletedMultipartUpload{Parts: done}})
	if errorCode(t, err) != "NoSuchUpload" {
		t.Fatalf("completing an aborted upload: %v", err)
	}
	if open, err := e.r2.ListOpenMultipartUploads(e.ctx, "proj-it", storagesvc.UploadWindow{}, 10); err != nil || len(open) != 0 {
		t.Fatalf("open uploads after the abort = %+v, %v", open, err)
	}
	if _, err := e.svc.S3Stat(e.ctx, "proj-it", "backups", "multi/aborted.bin"); err == nil {
		t.Fatal("an aborted upload was recorded")
	}
	id, _ = startUpload(t, client, "tiny", "p.bin")
	_, err = client.UploadPart(e.ctx, &s3.UploadPartInput{Bucket: aws.String("tiny"), Key: aws.String("p.bin"), UploadId: aws.String(id), PartNumber: aws.Int32(1), Body: bytes.NewReader(make([]byte, 17))})
	if errorCode(t, err) != "EntityTooLarge" {
		t.Fatalf("a part over the bucket's cap: %v", err)
	}
}
