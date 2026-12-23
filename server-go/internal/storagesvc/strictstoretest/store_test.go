package strictstoretest

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
)

const bucket = "platform"

func client(t *testing.T) (*Store, *s3.Client) {
	t.Helper()
	store := Start(t)
	return store, s3.NewFromConfig(aws.Config{Region: "auto", Credentials: credentials.NewStaticCredentialsProvider("test", "test", "")},
		func(o *s3.Options) { o.BaseEndpoint, o.UsePathStyle = aws.String(store.URL), true })
}

func put(t *testing.T, c *s3.Client, key, data string) {
	t.Helper()
	if _, err := c.PutObject(context.Background(), &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String(key), Body: strings.NewReader(data)}); err != nil {
		t.Fatal(err)
	}
}

func refused(t *testing.T, err error, code string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), code) {
		t.Fatalf("err = %v, want %s", err, code)
	}
}

func TestObjects(t *testing.T) {
	store, c := client(t)
	ctx, name := context.Background(), aws.String(bucket)
	then := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	store.SetClock(func() time.Time { return then })
	put(t, c, "a/one", "first")
	if _, err := c.CopyObject(ctx, &s3.CopyObjectInput{Bucket: name, Key: aws.String("a/two"), CopySource: aws.String(bucket + "/a/one")}); err != nil {
		t.Fatal(err)
	}
	_, err := c.CopyObject(ctx, &s3.CopyObjectInput{Bucket: name, Key: aws.String("a/x"), CopySource: aws.String(bucket + "/nope")})
	refused(t, err, "NoSuchKey")

	got, err := c.GetObject(ctx, &s3.GetObjectInput{Bucket: name, Key: aws.String("a/two")})
	if err != nil {
		t.Fatal(err)
	}
	if body, _ := io.ReadAll(got.Body); string(body) != "first" {
		t.Fatalf("copy holds %q", body)
	}
	head, err := c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: name, Key: aws.String("a/one")})
	if err != nil || aws.ToInt64(head.ContentLength) != 5 || !head.LastModified.Equal(then) {
		t.Fatalf("head = %+v, %v", head, err)
	}
	listed, err := c.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: name, Prefix: aws.String("a/")})
	if err != nil || len(listed.Contents) != 2 {
		t.Fatalf("list = %+v, %v", listed, err)
	}
	if _, err := c.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: name, Key: aws.String("a/one")}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DeleteObjects(ctx, &s3.DeleteObjectsInput{Bucket: name, Delete: &types.Delete{Objects: []types.ObjectIdentifier{{Key: aws.String("a/two")}}}}); err != nil {
		t.Fatal(err)
	}
	put(t, c, "b", "x")
	store.Remove("b")
	if keys := store.Keys(); len(keys) != 0 {
		t.Fatalf("left: %v", keys)
	}
}

type multipart struct {
	t  *testing.T
	c  *s3.Client
	id *string
}

func begin(t *testing.T, c *s3.Client, key string) multipart {
	t.Helper()
	out, err := c.CreateMultipartUpload(context.Background(), &s3.CreateMultipartUploadInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if err != nil {
		t.Fatal(err)
	}
	return multipart{t: t, c: c, id: out.UploadId}
}

func (m multipart) part(key string, number int32, size int) types.CompletedPart {
	m.t.Helper()
	out, err := m.c.UploadPart(context.Background(), &s3.UploadPartInput{Bucket: aws.String(bucket), Key: aws.String(key), UploadId: m.id,
		PartNumber: aws.Int32(number), Body: bytes.NewReader(make([]byte, size))})
	if err != nil {
		m.t.Fatal(err)
	}
	return types.CompletedPart{PartNumber: aws.Int32(number), ETag: out.ETag}
}

func (m multipart) complete(key string, parts ...types.CompletedPart) error {
	_, err := m.c.CompleteMultipartUpload(context.Background(), &s3.CompleteMultipartUploadInput{Bucket: aws.String(bucket), Key: aws.String(key),
		UploadId: m.id, MultipartUpload: &types.CompletedMultipartUpload{Parts: parts}})
	return err
}

// The store is as strict as the production one about the parts it joins.
func TestMultipartIsStrictAboutParts(t *testing.T) {
	store, c := client(t)
	ctx := context.Background()
	up := begin(t, c, "k")
	small, full, longer := up.part("k", 1, 1), up.part("k", 2, MinPartSize), up.part("k", 3, MinPartSize+1)
	refused(t, up.complete("k", small, full), "EntityTooSmall")
	refused(t, up.complete("k", full, longer), "InvalidPart")
	refused(t, up.complete("k", full, types.CompletedPart{PartNumber: aws.Int32(9), ETag: full.ETag}), "InvalidPart")
	refused(t, up.complete("k"), "MalformedXML")

	listed, err := c.ListParts(ctx, &s3.ListPartsInput{Bucket: aws.String(bucket), Key: aws.String("k"), UploadId: up.id, PartNumberMarker: aws.String("1")})
	if err != nil || len(listed.Parts) != 2 {
		t.Fatalf("parts after 1: %+v, %v", listed, err)
	}
	uploads, err := c.ListMultipartUploads(ctx, &s3.ListMultipartUploadsInput{Bucket: aws.String(bucket), Prefix: aws.String("k")})
	if err != nil || len(uploads.Uploads) != 1 || store.OpenUploads() != 1 {
		t.Fatalf("uploads: %+v, %v", uploads, err)
	}
	store.PutRawPart("k", 3, make([]byte, 1))
	listed, err = c.ListParts(ctx, &s3.ListPartsInput{Bucket: aws.String(bucket), Key: aws.String("k"), UploadId: up.id, PartNumberMarker: aws.String("2")})
	if err != nil || len(listed.Parts) != 1 || aws.ToInt64(listed.Parts[0].Size) != 1 {
		t.Fatalf("raw part: %+v, %v", listed, err)
	}
	if err := up.complete("k", full, types.CompletedPart{PartNumber: aws.Int32(3), ETag: listed.Parts[0].ETag}); err != nil {
		t.Fatal(err)
	}
	if data, ok := store.Object("k"); !ok || len(data) != MinPartSize+1 || store.OpenUploads() != 0 {
		t.Fatalf("joined %d bytes, %v", len(data), ok)
	}
	refused(t, up.complete("k", full), "NoSuchUpload")
}

func TestFailedAndAbortedCalls(t *testing.T) {
	store, c := client(t)
	ctx, name := context.Background(), aws.String(bucket)
	store.Fail(PutObject, 1)
	_, err := c.PutObject(ctx, &s3.PutObjectInput{Bucket: name, Key: aws.String("k"), Body: strings.NewReader("x")})
	refused(t, err, "InjectedFailure")
	put(t, c, "k", "x")
	store.Fail(CopyObject, 1)
	_, err = c.CopyObject(ctx, &s3.CopyObjectInput{Bucket: name, Key: aws.String("j"), CopySource: aws.String(bucket + "/k")})
	refused(t, err, "InjectedFailure")

	up := begin(t, c, "m")
	store.Fail(UploadPart, 1)
	_, err = c.UploadPart(ctx, &s3.UploadPartInput{Bucket: name, Key: aws.String("m"), UploadId: up.id, PartNumber: aws.Int32(1), Body: strings.NewReader("x")})
	refused(t, err, "InjectedFailure")
	part := up.part("m", 1, 1)
	store.Fail(ListParts, 1)
	_, err = c.ListParts(ctx, &s3.ListPartsInput{Bucket: name, Key: aws.String("m"), UploadId: up.id})
	refused(t, err, "InjectedFailure")
	store.Fail(Complete, 1)
	refused(t, up.complete("m", part), "InjectedFailure")
	if _, err := c.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{Bucket: name, Key: aws.String("m"), UploadId: up.id}); err != nil || store.OpenUploads() != 0 {
		t.Fatalf("abort: %v", err)
	}
	_, err = c.HeadObject(ctx, &s3.HeadObjectInput{Bucket: name, Key: aws.String("gone")})
	refused(t, err, "NotFound")
}
