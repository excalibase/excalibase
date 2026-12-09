package main

import (
	"context"

	"github.com/excalibase/provisioning-poc/internal/s3gateway/sigv4"
	"github.com/excalibase/provisioning-poc/internal/s3keys"
	"github.com/excalibase/provisioning-poc/internal/storagesvc"
)

// policyGatewayKeys and policyGatewayStorage answer every S3 gateway call with
// nothing in particular: the matrix asks who may reach the routes, not what
// they say.
type policyGatewayKeys struct{}

func (policyGatewayKeys) Authenticate(context.Context, sigv4.Check) (*s3keys.Key, []byte, error) {
	return nil, nil, sigv4.ErrDenied
}

func (policyGatewayKeys) Access(context.Context, string, string, s3keys.Operation) (*s3keys.Key, []byte, error) {
	return nil, nil, s3keys.ErrUnknownKey
}

type policyGatewayStorage struct{}

func (policyGatewayStorage) ListBuckets(context.Context, string) ([]storagesvc.Bucket, error) {
	return nil, nil
}

func (policyGatewayStorage) S3List(context.Context, string, string, storagesvc.S3ListRequest) (*storagesvc.S3ListResult, error) {
	return &storagesvc.S3ListResult{}, nil
}

func (policyGatewayStorage) S3Stat(context.Context, string, string, string) (*storagesvc.Object, error) {
	return nil, storagesvc.ErrObjectNotFound
}

func (policyGatewayStorage) S3ReadURL(context.Context, string, string, string) (string, *storagesvc.Object, error) {
	return "", nil, storagesvc.ErrObjectNotFound
}
