package storagesvc

import (
	"testing"
)

const (
	testProjABC        = "proj-abc"
	testBaseURL        = "https://x"
	testPlatformBucket = "platform-bucket"
)

// TestObjectKey_BuildsExpectedPrefix pins the storage layout. Changing
// this changes where every existing object lives — caller-of-last-resort
// to update both server + frontend.
func TestObjectKey_BuildsExpectedPrefix(t *testing.T) {
	cases := []struct {
		project, bucket, key, want string
	}{
		{testProjABC, "avatars", "u/123.png", "projects/proj-abc/buckets/avatars/u/123.png"},
		{testProjABC, "avatars", "/u/123.png", "projects/proj-abc/buckets/avatars/u/123.png"},
		{testProjABC, "files", "doc.pdf", "projects/proj-abc/buckets/files/doc.pdf"},
		// path.Clean normalises double slashes
		{testProjABC, "files", "//deeply//nested/file.txt", "projects/proj-abc/buckets/files/deeply/nested/file.txt"},
	}
	for _, c := range cases {
		got, err := objectKey(c.project, c.bucket, c.key)
		if err != nil {
			t.Errorf("objectKey(%q,%q,%q): %v", c.project, c.bucket, c.key, err)
			continue
		}
		if got != c.want {
			t.Errorf("objectKey(%q,%q,%q): got %q, want %q", c.project, c.bucket, c.key, got, c.want)
		}
	}
}

// TestObjectKey_RejectsTraversal covers the security boundary. Key prefixes
// keep one project's files invisible to another; ".." in user-supplied
// keys would let an attacker escape into another project's prefix.
func TestObjectKey_RejectsTraversal(t *testing.T) {
	bad := []string{
		"../escape",
		"foo/../../escape",
		"foo/../bar",
		"",
		"/",
	}
	for _, k := range bad {
		_, err := objectKey("proj-x", "bucket", k)
		if err == nil {
			t.Errorf("objectKey(proj-x, bucket, %q) should fail", k)
		}
	}
}

// TestObjectKey_RequiresProjectAndBucket — service code never calls with
// these empty, but tests catch regressions if a refactor drops a check.
func TestObjectKey_RequiresProjectAndBucket(t *testing.T) {
	if _, err := objectKey("", "bucket", "key"); err == nil {
		t.Error("empty project should fail")
	}
	if _, err := objectKey("proj", "", "key"); err == nil {
		t.Error("empty bucket should fail")
	}
}

// TestNewR2Client_RejectsMissingConfig — the client is constructed once
// at startup; if creds aren't set we want a hard failure at process boot,
// not a 500 on the first request.
func TestNewR2Client_RejectsMissingConfig(t *testing.T) {
	cases := []struct {
		name string
		cfg  R2Config
	}{
		{"missing key", R2Config{SecretAccessKey: "x", Endpoint: testBaseURL, Bucket: "b"}},
		{"missing secret", R2Config{AccessKeyID: "x", Endpoint: testBaseURL, Bucket: "b"}},
		{"missing endpoint", R2Config{AccessKeyID: "x", SecretAccessKey: "x", Bucket: "b"}},
		{"missing bucket", R2Config{AccessKeyID: "x", SecretAccessKey: "x", Endpoint: testBaseURL}},
	}
	for _, c := range cases {
		_, err := NewR2Client(c.cfg)
		if err == nil {
			t.Errorf("%s: expected error", c.name)
		}
	}
}
