package service

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
)

// storeSilenceLimit is how long a connection to the store may move nothing. A store that takes a connection and
// never answers would otherwise hold a backup, and every pause, resume and deletion behind it, without end.
const storeSilenceLimit = 5 * time.Minute

// shortShare is what a small request, made while others wait, gets of that limit.
const shortShare = 10

// endingSilentConnections is an HTTP client whose connections fail after limit without a byte either way.
func endingSilentConnections(limit time.Duration) *awshttp.BuildableClient {
	return awshttp.NewBuildableClient().WithTransportOptions(func(t *http.Transport) {
		dial := t.DialContext
		t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := dial(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			return movingConn{conn, limit}, nil
		}
	})
}

type movingConn struct {
	net.Conn
	limit time.Duration
}

// Each read and write puts off the end of both, so an upload that moves is not ended for waiting for its answer.
func (c movingConn) Read(p []byte) (int, error) {
	if err := c.SetDeadline(time.Now().Add(c.limit)); err != nil {
		return 0, err
	}
	n, err := c.Conn.Read(p)
	return n, silent(err)
}

func (c movingConn) Write(p []byte) (int, error) {
	if err := c.SetDeadline(time.Now().Add(c.limit)); err != nil {
		return 0, err
	}
	n, err := c.Conn.Write(p)
	return n, silent(err)
}

// storeSilent is not tried again: three tries would hold the other projects for three limits.
type storeSilent struct{ error }

func (e storeSilent) Unwrap() error        { return e.error }
func (e storeSilent) Timeout() bool        { return true }
func (e storeSilent) Temporary() bool      { return false }
func (e storeSilent) RetryableError() bool { return false }

func silent(err error) error {
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		return storeSilent{err}
	}
	return err
}

func (u *AWSS3Uploader) shortly(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, u.silence/shortShare)
}

// giveUpParts drops the parts of a failed multipart upload. The SDK's own abort gets the whole silence limit
// against a hung store, and none at all once the upload's context has ended.
func (u *AWSS3Uploader) giveUpParts(ctx context.Context, bucket, key string, cause error) {
	var failed manager.MultiUploadFailure
	if !errors.As(cause, &failed) {
		return
	}
	ctx, cancel := u.shortly(context.WithoutCancel(ctx))
	defer cancel()
	if _, err := u.client.AbortMultipartUpload(ctx, &s3.AbortMultipartUploadInput{
		Bucket: aws.String(bucket), Key: aws.String(key), UploadId: aws.String(failed.UploadID()),
	}); err != nil {
		log.Printf("WARN: give up the parts of %s/%s: %v", bucket, key, err)
	}
}
