package service

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"golang.org/x/sys/unix"
)

// storeSilenceLimit is how long a connection to the store may move nothing. A store that takes a connection and
// never answers would otherwise hold a backup, and every pause, resume and deletion behind it, without end.
const storeSilenceLimit = 5 * time.Minute

// shortShare is what a small request, made while others wait, gets of that limit.
const shortShare = 10

// endingSilentConnections is an HTTP client whose connections fail after limit without a byte either way.
// It is the SDK's own client with that added: AWS_CA_BUNDLE is configured on it.
func endingSilentConnections(base aws.HTTPClient, limit time.Duration) *awshttp.BuildableClient {
	client, ok := base.(*awshttp.BuildableClient)
	if !ok {
		client = awshttp.NewBuildableClient()
	}
	return client.WithTransportOptions(func(t *http.Transport) {
		onlyHTTP1(t)
		dial := t.DialContext
		t.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := dial(ctx, network, addr)
			if err != nil {
				return nil, err
			}
			boundUnsent(conn)
			return endingConn(conn, limit), nil
		}
	})
}

// unsentLimit is how much the system may hold that it has not yet put on the line. Without it megabytes wait in
// each connection after the last write, and on a thin line take longer than the silence limit to leave. What is
// on its way is not counted, so a far store is not slowed, as a smaller send buffer would.
const unsentLimit = 128 << 10

func boundUnsent(conn net.Conn) {
	tcp, ok := conn.(*net.TCPConn)
	if !ok {
		return
	}
	raw, err := tcp.SyscallConn()
	if err == nil {
		if ctlErr := raw.Control(func(fd uintptr) {
			err = unix.SetsockoptInt(int(fd), unix.IPPROTO_TCP, unix.TCP_NOTSENT_LOWAT, unsentLimit)
		}); ctlErr != nil {
			err = ctlErr
		}
	}
	if err != nil {
		log.Printf("WARN: a thin line to the backup store may be taken for a silent one: %v", err)
	}
}

func endingConn(conn net.Conn, limit time.Duration) net.Conn {
	return &movingConn{Conn: conn, limit: limit}
}

// An HTTP/2 connection is read all the time, so a reader that pauses would look like a silent store.
func onlyHTTP1(t *http.Transport) {
	t.Protocols = new(http.Protocols)
	t.Protocols.SetHTTP1(true)
	// Cloning the SDK's transport has already offered h2 in the TLS settings.
	if t.TLSClientConfig != nil {
		t.TLSClientConfig = t.TLSClientConfig.Clone()
		t.TLSClientConfig.NextProtos = nil
	}
}

type movingConn struct {
	net.Conn
	limit time.Duration
	// went is set by whichever side meets the limit first: the other then only sees a closed connection.
	went atomic.Bool
}

// Each read and write puts off the end of both, so an upload that moves is not ended for waiting for its answer.
func (c *movingConn) Read(p []byte) (int, error) {
	if err := c.SetDeadline(time.Now().Add(c.limit)); err != nil {
		return 0, c.silent(err)
	}
	n, err := c.Conn.Read(p)
	return n, c.silent(err)
}

func (c *movingConn) Write(p []byte) (int, error) {
	if c.went.Load() {
		return 0, storeSilent{net.ErrClosed}
	}
	if err := c.SetDeadline(time.Now().Add(c.limit)); err != nil {
		return 0, c.silent(err)
	}
	n, err := c.Conn.Write(p)
	return n, c.silent(err)
}

// storeSilent is not tried again: three tries would hold the other projects for three limits.
type storeSilent struct{ error }

func (e storeSilent) Unwrap() error        { return e.error }
func (e storeSilent) Timeout() bool        { return true }
func (e storeSilent) Temporary() bool      { return false }
func (e storeSilent) RetryableError() bool { return false }

func (c *movingConn) silent(err error) error {
	if err == nil {
		return nil
	}
	var timeout net.Error
	if errors.As(err, &timeout) && timeout.Timeout() {
		c.went.Store(true)
	}
	if c.went.Load() {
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
