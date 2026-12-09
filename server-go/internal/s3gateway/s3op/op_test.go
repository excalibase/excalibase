package s3op

import (
	"net/http"
	"net/url"
	"testing"
)

func parse(t *testing.T, method, path, rawQuery string) (Request, error) {
	t.Helper()
	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		t.Fatal(err)
	}
	return Parse(method, path, query)
}

func TestParse_Operations(t *testing.T) {
	cases := []struct {
		method, path, query string
		kind                Kind
		bucket, key         string
		op                  Access
	}{
		{http.MethodGet, "/", "", ListBuckets, "", "", Read},
		{http.MethodHead, "/photos", "", HeadBucket, "photos", "", Read},
		{http.MethodGet, "/photos", "location=", BucketLocation, "photos", "", Read},
		{http.MethodGet, "/photos/", "list-type=2&prefix=a%2F&delimiter=%2F&x-id=ListObjectsV2", ListObjects, "photos", "", Read},
		{http.MethodGet, "/photos/a/b.txt", "x-id=GetObject", GetObject, "photos", "a/b.txt", Read},
		{http.MethodHead, "/photos/a b.txt", "", HeadObject, "photos", "a b.txt", Read},
		{http.MethodPut, "/photos/a.txt", "x-id=PutObject", PutObject, "photos", "a.txt", Write},
		{http.MethodDelete, "/photos/a.txt", "x-id=DeleteObject", DeleteObject, "photos", "a.txt", Delete},
		{http.MethodPost, "/photos", "delete=", DeleteObjects, "photos", "", Delete},
		{http.MethodPost, "/photos/a.bin", "uploads=", CreateMultipart, "photos", "a.bin", Write},
		{http.MethodPut, "/photos/a.bin", "partNumber=2&uploadId=u1", UploadPart, "photos", "a.bin", Write},
		{http.MethodPost, "/photos/a.bin", "uploadId=u1", CompleteMultipart, "photos", "a.bin", Write},
		{http.MethodDelete, "/photos/a.bin", "uploadId=u1", AbortMultipart, "photos", "a.bin", Write},
		{http.MethodGet, "/photos/a.bin", "uploadId=u1", ListParts, "photos", "a.bin", Write},
	}
	for _, c := range cases {
		got, err := parse(t, c.method, c.path, c.query)
		if err != nil {
			t.Errorf("%s %s?%s: %v", c.method, c.path, c.query, err)
			continue
		}
		if got.Kind != c.kind || got.Bucket != c.bucket || got.Key != c.key || got.Op != c.op {
			t.Errorf("%s %s?%s = %+v, want %v %q %q op %v", c.method, c.path, c.query, got, c.kind, c.bucket, c.key, c.op)
		}
	}
}

func TestParse_WhatIsNotInV1IsNotImplementedButStillClassedByItsVerb(t *testing.T) {
	for _, c := range []struct {
		method, path, query string
		op                  Access
	}{
		{http.MethodGet, "/photos/a.txt", "acl=", Read},
		{http.MethodPut, "/photos/a.txt", "tagging=", Write},
		{http.MethodGet, "/photos", "", Read},
		{http.MethodPut, "/photos", "", Write},
		{http.MethodDelete, "/photos", "", Delete},
		{http.MethodPatch, "/photos/a.txt", "", Write},
		{http.MethodGet, "/photos", "versioning=", Read},
	} {
		got, err := parse(t, c.method, c.path, c.query)
		if err != nil || got.Kind != NotImplemented || got.Op != c.op {
			t.Errorf("%s %s?%s = %+v, %v; want NotImplemented with op %v", c.method, c.path, c.query, got, err, c.op)
		}
	}
}

func TestParse_PathTricksNeverNameAnotherBucketOrEscape(t *testing.T) {
	for _, path := range []string{
		"/photos/../other/a.txt", "/photos/./a.txt", "/photos//a.txt", "/../other", "/photos/a/../../b",
		"/photos/a\\b", "/PHOTOS/a", "/ph/a", "/-photos/a", "/photos-/a", "/ph%2Fotos/a",
	} {
		if got, err := parse(t, http.MethodGet, path, ""); err == nil && got.Kind != NotImplemented {
			t.Errorf("%q parsed as %+v", path, got)
		}
	}
	got, err := parse(t, http.MethodGet, "/photos/a%2Fb/c", "")
	if err != nil || got.Bucket != "photos" || got.Key != "a%2Fb/c" {
		t.Errorf("an encoded slash in a key stays a literal key: %+v %v", got, err)
	}
}
