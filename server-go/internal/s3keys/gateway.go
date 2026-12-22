package s3keys

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/excalibase/provisioning-poc/internal/s3gateway/sigv4"
)

// ErrNotPermitted means the key is good but its flags or bucket list do not
// cover what was asked.
var ErrNotPermitted = errors.New("the S3 access key may not do this")

// GrantKey is the key a key's grants are sealed under, derived from its
// secret so every replica agrees on it and a revoked key's grants stop
// opening. It is not the signing key and signs nothing a client could send.
func GrantKey(secret string) []byte {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("excalibase-s3-gateway-grant-v1"))
	return mac.Sum(nil)
}

// Authenticate decides whether a signature is the key's. Every way a key can
// fail to be good (never issued, expired, revoked, wrong signature) is one
// answer, sigv4.ErrDenied; an error that is not that one means the platform
// could not tell, and nothing about the key has been changed. The bytes are
// the key's GrantKey.
func (s *Service) Authenticate(ctx context.Context, check sigv4.Check) (*Key, []byte, error) {
	key, secret, err := s.Resolve(ctx, check.AccessKeyID)
	if errors.Is(err, ErrUnknownKey) {
		return nil, nil, sigv4.ErrDenied
	}
	if err != nil {
		return nil, nil, err
	}
	if _, ok := sigv4.VerifyWithSecret(secret, check); !ok {
		return nil, nil, sigv4.ErrDenied
	}
	// Only after the signature: a caller who has just a key id learns nothing
	// about the project. The operation is not known yet, so a suspended owner
	// passes here and is held to the write rule by Access.
	if err := s.checkProject(ctx, key.ProjectID, OpRead); err != nil {
		return nil, nil, err
	}
	return key, GrantKey(secret), nil
}

// Access resolves a key afresh and checks it may perform op on bucket; an
// empty bucket is a listing of the project's buckets, which needs only the
// read flag. The project is always the key's own. The bytes are its GrantKey.
func (s *Service) Access(ctx context.Context, accessKeyID, bucket string, op Operation) (*Key, []byte, error) {
	key, secret, err := s.Resolve(ctx, accessKeyID)
	if err != nil {
		return nil, nil, err
	}
	if !key.Permits(bucket, op) {
		return nil, nil, ErrNotPermitted
	}
	if err := s.checkProject(ctx, key.ProjectID, op); err != nil {
		return nil, nil, err
	}
	return key, GrantKey(secret), nil
}

// checkProject refuses a project that may not be served. A deleted or
// being-deleted project is refused for every call, a suspended owner's, and a
// project that is not running (paused, pausing, failed), only for calls that
// change something (reads follow Studio's storage routes, which refuse only a
// project under teardown).
// A read that fails is returned as itself and the key is left alone.
func (s *Service) checkProject(ctx context.Context, projectID string, op Operation) error {
	if s.serving == nil {
		return nil
	}
	err := s.serving.CheckServing(ctx, projectID)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, ErrOwnerSuspended):
		if op == OpRead {
			return nil
		}
		return ErrProjectNotServing
	case errors.Is(err, ErrProjectReadOnly):
		// Reads stay open, as Studio's storage routes keep them open; nothing may change the files.
		if op == OpRead {
			return nil
		}
		return ErrProjectNotServing
	case errors.Is(err, ErrProjectNotServing):
		return ErrProjectNotServing
	}
	return fmt.Errorf("check the project of S3 access key: %w", err)
}
