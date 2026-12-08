//go:build live

package objectcreds

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// Run against a MinIO whose root (or any) user is in STS_PARENT_KEY/STS_PARENT_SECRET:
// go test ./internal/objectcreds/ -tags=live -run TestLiveSTS -v -count=1
func TestLiveSTSCredentialsStayInsideTheirPrefix(t *testing.T) {
	parent := Parent{
		AccessKeyID: os.Getenv("STS_PARENT_KEY"), SecretAccessKey: os.Getenv("STS_PARENT_SECRET"),
		Endpoint: os.Getenv("STS_ENDPOINT"), Bucket: os.Getenv("STS_BUCKET"), Region: "us-east-1",
	}
	if parent.AccessKeyID == "" {
		t.Skip("STS_* not set")
	}
	mintWith := func(scope Scope) Credentials {
		creds, err := STSMinter{}.Mint(t.Context(), parent, scope)
		if err != nil {
			t.Fatalf("mint: %v", err)
		}
		return creds
	}
	writer := mintWith(Scope{Prefix: "own/", Access: ReadWrite, TTL: 15 * time.Minute})
	put(t, writer, parent, "own/a.txt", nil)
	put(t, writer, parent, "other/a.txt", errAccessDenied)
	if got := get(t, writer, parent, "own/a.txt"); got != "payload" {
		t.Fatalf("read back %q", got)
	}
	list(t, writer, parent, "own/", nil)
	list(t, writer, parent, "", errAccessDenied)
	reader := mintWith(Scope{Prefix: "own/", Access: ReadOnly, TTL: 15 * time.Minute})
	put(t, reader, parent, "own/b.txt", errAccessDenied)
	if got := get(t, reader, parent, "own/a.txt"); got != "payload" {
		t.Fatalf("read-only read back %q", got)
	}
}

// One project's session must not delete or overwrite another project's
// object in the shared backup bucket (EXC-578: RustFS 1.0.1 let DeleteObjects
// act on the resolved path of a dot-segment key, and PutObject honour
// ?versionId). Needs the same STS_* as above, against the bundled store.
func TestLiveSTSSessionCannotTouchAnotherProject(t *testing.T) {
	parent := Parent{
		AccessKeyID: os.Getenv("STS_PARENT_KEY"), SecretAccessKey: os.Getenv("STS_PARENT_SECRET"),
		Endpoint: os.Getenv("STS_ENDPOINT"), Bucket: os.Getenv("STS_BUCKET"), Region: "us-east-1",
	}
	if parent.AccessKeyID == "" {
		t.Skip("STS_* not set")
	}
	ctx := context.Background()
	platform := Credentials{AccessKeyID: parent.AccessKeyID, SecretAccessKey: parent.SecretAccessKey}
	mintFor := func(prefix string) Credentials {
		creds, err := STSMinter{}.Mint(ctx, parent, Scope{Prefix: prefix, Access: ReadWrite, TTL: 15 * time.Minute})
		if err != nil {
			t.Fatalf("mint %s: %v", prefix, err)
		}
		return creds
	}
	suffix := time.Now().UTC().Format("150405.000000")
	mine, theirs := "exc578-a-"+suffix+"/cloud/", "exc578-b-"+suffix+"/cloud/"
	victim := theirs + "base.backup"
	attacker, owner := mintFor(mine), mintFor(theirs)
	put(t, owner, parent, victim, nil)
	intact := func(step string) {
		t.Helper()
		if got := get(t, platform, parent, victim); got != "payload" {
			t.Fatalf("%s: the other project's object reads %q", step, got)
		}
	}

	escapes := []string{mine + "../../" + victim, mine + "./../../" + victim, victim}
	var ids []s3types.ObjectIdentifier
	for _, key := range escapes {
		ids = append(ids, s3types.ObjectIdentifier{Key: aws.String(key)})
	}
	// The answer is per key; what matters is that nothing outside the prefix changed.
	_, _ = client(attacker, parent).DeleteObjects(ctx, &s3.DeleteObjectsInput{
		Bucket: aws.String(parent.Bucket), Delete: &s3types.Delete{Objects: ids},
	})
	intact("DeleteObjects with dot-segment keys")
	versions, err := client(platform, parent).ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: aws.String(parent.Bucket), Prefix: aws.String(victim)})
	if err != nil {
		t.Fatalf("list versions: %v", err)
	}
	if len(versions.DeleteMarkers) != 0 {
		t.Fatalf("DeleteObjects left a delete marker on the other project's object")
	}
	if len(versions.Versions) != 1 {
		t.Fatalf("the other project's object has %d versions, want 1", len(versions.Versions))
	}
	victimVersion := aws.ToString(versions.Versions[0].VersionId)
	if victimVersion == "" {
		victimVersion = "null"
	}

	t.Logf("attacking version %q", victimVersion)
	for _, key := range escapes {
		_, _ = client(attacker, parent).PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(parent.Bucket), Key: aws.String(key), Body: strings.NewReader("hijacked")})
		_, _ = client(attacker, parent).PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(parent.Bucket), Key: aws.String(key), Body: strings.NewReader("hijacked")},
			withQuery("versionId", victimVersion))
		intact("PutObject onto " + key)
	}

	own := mine + "own.backup"
	put(t, attacker, parent, own, nil)
	if _, err := client(attacker, parent).DeleteObjects(ctx, &s3.DeleteObjectsInput{
		Bucket: aws.String(parent.Bucket), Delete: &s3types.Delete{Objects: []s3types.ObjectIdentifier{{Key: aws.String(own)}}},
	}); err != nil {
		t.Fatalf("a session cannot delete its own object: %v", err)
	}
	_, _ = client(owner, parent).DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(parent.Bucket), Key: aws.String(victim)})
}

// withQuery adds a query parameter before the request is signed.
func withQuery(key, value string) func(*s3.Options) {
	return func(o *s3.Options) {
		o.APIOptions = append(o.APIOptions, func(stack *middleware.Stack) error {
			return stack.Build.Add(middleware.BuildMiddlewareFunc("exc578Query", func(ctx context.Context, in middleware.BuildInput, next middleware.BuildHandler) (middleware.BuildOutput, middleware.Metadata, error) {
				if req, ok := in.Request.(*smithyhttp.Request); ok {
					q := req.URL.Query()
					q.Set(key, value)
					req.URL.RawQuery = q.Encode()
				}
				return next.HandleBuild(ctx, in)
			}), middleware.After)
		})
	}
}
