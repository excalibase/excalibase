package s3keys

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/s3gateway/sigv4"
)

func signedCheck(secret, accessKeyID string) sigv4.Check {
	check := sigv4.Check{
		AccessKeyID: accessKeyID, ScopeDate: "20261018", Region: "us-east-1", AmzDate: "20261018T120000Z",
		CanonicalRequest: "GET\n/photos/a.txt\n\nhost:s3.test\n\nhost\nUNSIGNED-PAYLOAD",
	}
	check.Signature = check.SignWith(secret)
	return check
}

func issued(t *testing.T, h *harness, request CreateRequest) (string, *Key) {
	t.Helper()
	secret, key, err := h.svc.Create(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	return secret, key
}

func TestAuthenticate_AcceptsTheKeysOwnSignatureAndReturnsItsGrantKeyNeverTheSigningKey(t *testing.T) {
	h := newHarness()
	secret, key := issued(t, h, readWrite())
	check := signedCheck(secret, key.AccessKeyID)
	got, grantKey, err := h.svc.Authenticate(context.Background(), check)
	if err != nil || got.ID != key.ID || !bytes.Equal(grantKey, GrantKey(secret)) {
		t.Fatalf("got %v, %x, %v", got, grantKey, err)
	}
	if signing, _ := sigv4.VerifyWithSecret(secret, check); bytes.Equal(grantKey, signing) {
		t.Fatal("the grant key is the day's signing key")
	}
	if _, otherKey, _ := h.svc.Access(context.Background(), key.AccessKeyID, "photos", OpRead); !bytes.Equal(otherKey, grantKey) {
		t.Fatal("Access and Authenticate disagree on the grant key")
	}
}

func TestAuthenticate_WrongSecretUnknownAndRevokedKeysAreAllDenied(t *testing.T) {
	h := newHarness()
	secret, key := issued(t, h, readWrite())
	if _, _, err := h.svc.Authenticate(context.Background(), signedCheck("not-the-secret", key.AccessKeyID)); !errors.Is(err, sigv4.ErrDenied) {
		t.Fatalf("wrong secret: %v", err)
	}
	if _, _, err := h.svc.Authenticate(context.Background(), signedCheck(secret, "EXS3NOSUCHKEY000000")); !errors.Is(err, sigv4.ErrDenied) {
		t.Fatalf("unknown key: %v", err)
	}
	if _, err := h.svc.Revoke(context.Background(), project, key.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.svc.Authenticate(context.Background(), signedCheck(secret, key.AccessKeyID)); !errors.Is(err, sigv4.ErrDenied) {
		t.Fatalf("revoked key: %v", err)
	}
}

func TestAuthenticate_AnOutageIsNotADenialAndRevokesNothing(t *testing.T) {
	h := newHarness()
	secret, key := issued(t, h, readWrite())
	h.store.failOn = "find"
	_, _, err := h.svc.Authenticate(context.Background(), signedCheck(secret, key.AccessKeyID))
	if err == nil || errors.Is(err, sigv4.ErrDenied) {
		t.Fatalf("a store outage must surface as itself, got %v", err)
	}
	h.store.failOn = ""
	h.standing.err = errors.New("membership store is down")
	if _, _, err = h.svc.Authenticate(context.Background(), signedCheck(secret, key.AccessKeyID)); err == nil || errors.Is(err, sigv4.ErrDenied) {
		t.Fatalf("a standing outage must surface as itself, got %v", err)
	}
	h.standing.err = nil
	if _, _, err = h.svc.Authenticate(context.Background(), signedCheck(secret, key.AccessKeyID)); err != nil {
		t.Fatalf("the key must survive both outages: %v", err)
	}
	if _, ok := h.secrets.secrets[project+"/"+key.AccessKeyID]; !ok {
		t.Fatal("the secret must survive the outages")
	}
}

func TestAccess_ChecksTheFlagsAndTheBucketScopeEveryTime(t *testing.T) {
	h := newHarness()
	request := readWrite()
	request.Buckets = []string{"photos"}
	_, key := issued(t, h, request)
	ctx := context.Background()
	if _, _, err := h.svc.Access(ctx, key.AccessKeyID, "photos", OpRead); err != nil {
		t.Fatalf("read of a named bucket: %v", err)
	}
	for name, call := range map[string]func() error{
		"delete without the flag": func() error { _, _, err := h.svc.Access(ctx, key.AccessKeyID, "photos", OpDelete); return err },
		"a bucket not named":      func() error { _, _, err := h.svc.Access(ctx, key.AccessKeyID, "backups", OpRead); return err },
	} {
		if err := call(); !errors.Is(err, ErrNotPermitted) {
			t.Errorf("%s: err = %v, want ErrNotPermitted", name, err)
		}
	}
	if _, err := h.svc.Revoke(ctx, project, key.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := h.svc.Access(ctx, key.AccessKeyID, "photos", OpRead); !errors.Is(err, ErrUnknownKey) {
		t.Fatalf("revoked key: %v", err)
	}
}

func TestAccess_NoBucketMeansListingNeedsOnlyTheReadFlag(t *testing.T) {
	h := newHarness()
	writeOnly := readWrite()
	writeOnly.Read = false
	_, key := issued(t, h, writeOnly)
	if _, _, err := h.svc.Access(context.Background(), key.AccessKeyID, "", OpRead); !errors.Is(err, ErrNotPermitted) {
		t.Fatalf("listing buckets without read: %v", err)
	}
}
