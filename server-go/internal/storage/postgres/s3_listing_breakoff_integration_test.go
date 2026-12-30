//go:build integration

package postgres

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	awscreds "github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	"github.com/excalibase/provisioning-poc/internal/credgen"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/handler"
	"github.com/excalibase/provisioning-poc/internal/ratelimit"
	"github.com/excalibase/provisioning-poc/internal/s3gateway"
	"github.com/excalibase/provisioning-poc/internal/s3keys"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
	"github.com/go-chi/chi/v5"
)

type oneSecret struct{ value string }

func (s *oneSecret) Put(_, _, secret string) error   { s.value = secret; return nil }
func (s *oneSecret) Get(_, _ string) (string, error) { return s.value, nil }
func (s *oneSecret) Delete(_, _ string) error        { return nil }

type alwaysThere struct{}

func (alwaysThere) CanUse(context.Context, string, string) (bool, error)       { return true, nil }
func (alwaysThere) BucketExists(context.Context, string, string) (bool, error) { return true, nil }

// What a sync tool gets when the database goes silent in the middle of a
// listing: an S3 error it tries again, never a short list that says it is whole.
func TestAnS3ListingThatBreaksOffIsRetriedAndNeverShort(t *testing.T) {
	store, proxy := proxiedStore(t)
	ctx := context.Background()
	svc := storagesvc.NewService(store, nil, nil)
	if err := store.CreateUser(ctx, &domain.User{ID: "dev", Username: "dev", Email: "dev@example.test", PasswordHash: "x", Role: "user", Active: true}); err != nil {
		t.Fatal(err)
	}
	seed(t, store, `INSERT INTO storage_buckets (id, project_id, name) VALUES ('b1', 'p1', 'photos')`, seedObjects)
	keys := s3keys.NewService(s3keys.NewPostgresStore(store.DB()), &oneSecret{}, alwaysThere{}, alwaysThere{})
	secret, key, err := keys.Create(credgen.Unchecked(ctx), s3keys.CreateRequest{ProjectID: "p1", Name: "it", Actor: "dev", Permissions: s3keys.Permissions{Read: true}})
	if err != nil {
		t.Fatal(err)
	}

	router := chi.NewRouter()
	handler.NewS3GatewayHandler(keys, svc).Routes(router)
	control := httptest.NewServer(router)
	defer control.Close()
	httpControl, err := s3gateway.NewHTTPControl(control.URL, func() (string, error) { return "t", nil })
	if err != nil {
		t.Fatal(err)
	}
	gateway := s3gateway.New(s3gateway.Config{Control: httpControl, Failures: s3gateway.NewFailures(ratelimit.NewMemory(), 0, 0), Store: http.DefaultClient})
	var asked atomic.Int32
	var databaseBack atomic.Bool
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		gateway.ServeHTTP(w, r)
		// The database answers again after the request that met the silence.
		if databaseBack.CompareAndSwap(true, false) {
			proxy.set(false, -1)
		}
	}))
	defer front.Close()
	list := func(attempts int) (*s3.ListObjectsV2Output, error) {
		client := s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: aws.String(front.URL), UsePathStyle: true,
			Credentials: awscreds.NewStaticCredentialsProvider(key.AccessKeyID, secret, ""), RetryMaxAttempts: attempts})
		return client.ListObjectsV2(ctx, &s3.ListObjectsV2Input{Bucket: aws.String("photos")})
	}
	whole := func(out *s3.ListObjectsV2Output, err error) {
		t.Helper()
		if err != nil || len(out.Contents) != 900 || aws.ToBool(out.IsTruncated) {
			t.Fatalf("want the 900 objects, got %v %v", out, err)
		}
	}
	whole(list(1))

	proxy.set(false, 20000)
	out, err := list(1)
	if err == nil {
		t.Fatalf("900 objects, the listing says %d, truncated=%v, and no error", len(out.Contents), aws.ToBool(out.IsTruncated))
	}
	var apiErr smithy.APIError
	var httpErr *awshttp.ResponseError
	if !errors.As(err, &apiErr) || apiErr.ErrorCode() != "ServiceUnavailable" || !errors.As(err, &httpErr) || httpErr.HTTPStatusCode() != http.StatusServiceUnavailable {
		t.Fatalf("want 503 ServiceUnavailable, got %v", err)
	}
	proxy.set(false, -1)
	whole(list(1))

	// A client with retries meets the silence once and ends with the whole list.
	asked.Store(0)
	databaseBack.Store(true)
	proxy.set(false, 20000)
	whole(list(3))
	if n := asked.Load(); n != 2 {
		t.Errorf("the client asked %d times, want 2", n)
	}
}
