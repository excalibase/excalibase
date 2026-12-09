package s3keys

import (
	"context"
	"errors"

	"github.com/excalibase/provisioning-poc/internal/s3gateway/sigv4"
)

// ErrNotPermitted means the key is good but its flags or bucket list do not
// cover what was asked.
var ErrNotPermitted = errors.New("the S3 access key may not do this")

// Authenticate decides whether a signature is the key's. Every way a key can
// fail to be good (never issued, expired, revoked, wrong signature) is one
// answer, sigv4.ErrDenied; an error that is not that one means the platform
// could not tell, and nothing about the key has been changed.
func (s *Service) Authenticate(ctx context.Context, check sigv4.Check) (*Key, []byte, error) {
	key, secret, err := s.Resolve(ctx, check.AccessKeyID)
	if errors.Is(err, ErrUnknownKey) {
		return nil, nil, sigv4.ErrDenied
	}
	if err != nil {
		return nil, nil, err
	}
	signingKey, ok := sigv4.VerifyWithSecret(secret, check)
	if !ok {
		return nil, nil, sigv4.ErrDenied
	}
	return key, signingKey, nil
}

// Access resolves a key afresh and checks it may perform op on bucket; an
// empty bucket is a listing of the project's buckets, which needs only the
// read flag. The project is always the key's own.
func (s *Service) Access(ctx context.Context, accessKeyID, bucket string, op Operation) (*Key, error) {
	key, _, err := s.Resolve(ctx, accessKeyID)
	if err != nil {
		return nil, err
	}
	if !key.Permits(bucket, op) {
		return nil, ErrNotPermitted
	}
	return key, nil
}
