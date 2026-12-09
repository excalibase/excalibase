package s3gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/s3gateway/sigv4"
	"github.com/excalibase/provisioning-poc/internal/s3gateway/wire"
)

// Control is the control plane as the gateway sees it. Every call after
// Authenticate names the access key it acts for and carries the grant
// Authenticate returned in sigv4.Grant.Principal; every refusal is a
// *sigv4.Error.
type Control interface {
	Authenticate(ctx context.Context, check sigv4.Check) (*sigv4.Grant, error)
	Buckets(ctx context.Context, request wire.BucketRequest) ([]wire.BucketInfo, error)
	Bucket(ctx context.Context, request wire.BucketRequest) error
	List(ctx context.Context, request wire.ListRequest) (*wire.ListResponse, error)
	Object(ctx context.Context, request wire.ObjectRequest) (*wire.ObjectResponse, error)
	BeginPut(ctx context.Context, request wire.PutRequest) (*wire.PutResponse, error)
	FinishPut(ctx context.Context, request wire.PutDoneRequest) (*wire.PutDoneResponse, error)
	Delete(ctx context.Context, request wire.DeleteRequest) error
	DeleteMany(ctx context.Context, request wire.DeleteManyRequest) (*wire.DeleteManyResponse, error)
	CreateMultipart(ctx context.Context, request wire.MultipartCreateRequest) (*wire.MultipartCreateResponse, error)
	PartLink(ctx context.Context, request wire.MultipartPartRequest) (*wire.MultipartPartResponse, error)
	CompleteMultipart(ctx context.Context, request wire.MultipartCompleteRequest) (*wire.PutDoneResponse, error)
	AbortMultipart(ctx context.Context, request wire.MultipartUpload) error
	ListParts(ctx context.Context, request wire.MultipartListRequest) (*wire.MultipartListResponse, error)
}

const (
	maxControlReply = 4 << 20
	controlTimeout  = 30 * time.Second
	// confirmTimeout covers the server-side copy of a large object onto its key.
	confirmTimeout = 10 * time.Minute
)

// HTTPControl calls the control plane's S3 gateway routes with the gateway's
// service token. Token is read per call so a rotated token is picked up.
type HTTPControl struct {
	BaseURL string
	Token   func() (string, error)
	Client  *http.Client
}

func unavailable() *sigv4.Error {
	return &sigv4.Error{Status: http.StatusServiceUnavailable, Code: "ServiceUnavailable", Message: "please retry the request later"}
}

func (c *HTTPControl) call(ctx context.Context, name string, in, out any) error {
	return c.callWithin(ctx, controlTimeout, name, in, out)
}

func (c *HTTPControl) callWithin(ctx context.Context, timeout time.Duration, name string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	token, err := c.Token()
	if err != nil {
		log.Printf("s3 gateway: no service token: %v", err)
		return unavailable()
	}
	raw, err := json.Marshal(in)
	if err != nil {
		return unavailable()
	}
	target, err := url.JoinPath(c.BaseURL, wire.Path+name)
	if err != nil {
		return unavailable()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(raw))
	if err != nil {
		return unavailable()
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	req.Header.Set(headerContentType, "application/json")
	resp, err := c.Client.Do(req)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			log.Printf("s3 gateway: control plane call %s: %v", name, err)
		}
		return unavailable()
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxControlReply))
	if err != nil {
		return unavailable()
	}
	if resp.StatusCode != http.StatusOK {
		return refusal(name, resp.StatusCode, body)
	}
	if err := json.Unmarshal(body, out); err != nil {
		log.Printf("s3 gateway: control plane answered %s with something unreadable", name)
		return unavailable()
	}
	return nil
}

// refusal turns the control plane's S3-shaped error into ours. Anything that
// is not one (a wrong or expired token, a proxy's page) is the gateway's own
// fault and reaches clients as unavailable, with the reason only in the log.
func refusal(name string, status int, body []byte) error {
	var failure wire.ErrorBody
	if json.Unmarshal(body, &failure) != nil || failure.Code == "" {
		log.Printf("s3 gateway: control plane refused %s with status %d", name, status)
		return unavailable()
	}
	return &sigv4.Error{Status: failure.Status, Code: failure.Code, Message: failure.Message}
}

func (c *HTTPControl) Authenticate(ctx context.Context, check sigv4.Check) (*sigv4.Grant, error) {
	var reply wire.AuthorizeResponse
	if err := c.call(ctx, wire.Authorize, check, &reply); err != nil {
		return nil, err
	}
	if reply.Grant == "" {
		return nil, unavailable()
	}
	return &sigv4.Grant{Principal: reply.Grant}, nil
}

func (c *HTTPControl) Buckets(ctx context.Context, request wire.BucketRequest) ([]wire.BucketInfo, error) {
	var reply wire.BucketsResponse
	err := c.call(ctx, wire.Buckets, request, &reply)
	return reply.Buckets, err
}

func (c *HTTPControl) Bucket(ctx context.Context, request wire.BucketRequest) error {
	var reply struct{}
	return c.call(ctx, wire.Bucket, request, &reply)
}

func (c *HTTPControl) List(ctx context.Context, request wire.ListRequest) (*wire.ListResponse, error) {
	var reply wire.ListResponse
	if err := c.call(ctx, wire.Objects, request, &reply); err != nil {
		return nil, err
	}
	return &reply, nil
}

func (c *HTTPControl) Object(ctx context.Context, request wire.ObjectRequest) (*wire.ObjectResponse, error) {
	var reply wire.ObjectResponse
	if err := c.call(ctx, wire.Object, request, &reply); err != nil {
		return nil, err
	}
	return &reply, nil
}

func (c *HTTPControl) BeginPut(ctx context.Context, request wire.PutRequest) (*wire.PutResponse, error) {
	var reply wire.PutResponse
	if err := c.call(ctx, wire.Put, request, &reply); err != nil {
		return nil, err
	}
	return &reply, nil
}

func (c *HTTPControl) FinishPut(ctx context.Context, request wire.PutDoneRequest) (*wire.PutDoneResponse, error) {
	var reply wire.PutDoneResponse
	if err := c.callWithin(ctx, confirmTimeout, wire.PutDone, request, &reply); err != nil {
		return nil, err
	}
	return &reply, nil
}

func (c *HTTPControl) Delete(ctx context.Context, request wire.DeleteRequest) error {
	var reply struct{}
	return c.call(ctx, wire.Delete, request, &reply)
}

func (c *HTTPControl) DeleteMany(ctx context.Context, request wire.DeleteManyRequest) (*wire.DeleteManyResponse, error) {
	var reply wire.DeleteManyResponse
	if err := c.callWithin(ctx, confirmTimeout, wire.DeleteMany, request, &reply); err != nil {
		return nil, err
	}
	return &reply, nil
}

func (c *HTTPControl) CreateMultipart(ctx context.Context, request wire.MultipartCreateRequest) (*wire.MultipartCreateResponse, error) {
	var reply wire.MultipartCreateResponse
	if err := c.call(ctx, wire.MultipartCreate, request, &reply); err != nil {
		return nil, err
	}
	return &reply, nil
}

func (c *HTTPControl) PartLink(ctx context.Context, request wire.MultipartPartRequest) (*wire.MultipartPartResponse, error) {
	var reply wire.MultipartPartResponse
	if err := c.call(ctx, wire.MultipartPart, request, &reply); err != nil {
		return nil, err
	}
	return &reply, nil
}

func (c *HTTPControl) CompleteMultipart(ctx context.Context, request wire.MultipartCompleteRequest) (*wire.PutDoneResponse, error) {
	var reply wire.PutDoneResponse
	if err := c.callWithin(ctx, confirmTimeout, wire.MultipartComplete, request, &reply); err != nil {
		return nil, err
	}
	return &reply, nil
}

func (c *HTTPControl) AbortMultipart(ctx context.Context, request wire.MultipartUpload) error {
	var reply struct{}
	return c.call(ctx, wire.MultipartAbort, request, &reply)
}

func (c *HTTPControl) ListParts(ctx context.Context, request wire.MultipartListRequest) (*wire.MultipartListResponse, error) {
	var reply wire.MultipartListResponse
	if err := c.call(ctx, wire.MultipartParts, request, &reply); err != nil {
		return nil, err
	}
	return &reply, nil
}

// NewHTTPControl returns a client for the control plane at baseURL.
func NewHTTPControl(baseURL string, token func() (string, error)) (*HTTPControl, error) {
	parsed, err := url.Parse(baseURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, fmt.Errorf("the control plane address %q is not an http(s) URL", baseURL)
	}
	return &HTTPControl{BaseURL: baseURL, Token: token, Client: &http.Client{}}, nil
}
