// Package cpclient is the SSH bastion's side of the control plane (EXC-966):
// the authorize, recheck and report calls, the key list and deny-list pulls
// and the host key fetch, all with the bastion's one service token. Every failure is an error
// the bastion treats as a refusal: a timeout, a status other than 200, a
// redirect, an oversized or unreadable body. The token is never logged.
package cpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// The control plane's routes for the bastion, on its in-cluster listener.
const (
	pathAuthorize = "/internal/ssh/authorize"
	pathRecheck   = "/internal/ssh/recheck"
	pathReport    = "/internal/ssh/report"
	pathKeys      = "/internal/ssh/keys"
	pathDenyList  = "/internal/ssh/denylist"
	pathHostKey   = "/api/vault/secrets/ssh-bastion/host-key"
)

// The largest answer each call reads; anything longer is refused whole.
const (
	maxAuthorizeReply = 16 << 10
	maxRecheckReply   = 1 << 20
	maxReportReply    = 16 << 10
	maxKeysReply      = 32 << 20
	maxDenyReply      = 32 << 20
	maxHostKeyReply   = 64 << 10
	maxTokenBytes     = 4 << 10
)

// callFailed names the path of a failed call and its cause.
const callFailed = "control plane %s: %w"

// defaultCallTimeout bounds any one call when the caller's context does not
// end sooner.
const defaultCallTimeout = 30 * time.Second

var (
	errNoToken      = errors.New("control plane: no usable service token")
	errTooLarge     = errors.New("control plane: answer too large")
	errUnreadable   = errors.New("control plane: answer not readable")
	errBadAnswer    = errors.New("control plane: answer not valid")
	errNotFollowing = errors.New("control plane: redirect refused")
)

// Config is where the control plane is and how to prove who we are.
type Config struct {
	// BaseURL is the control plane's internal listener, http(s)://host:port.
	BaseURL string
	// Token returns the bastion's service token; it is read on every call so
	// a rotated token is picked up.
	Token func() (string, error)
	// HTTPClient replaces the default client (tests).
	HTTPClient *http.Client
	Logger     *slog.Logger
}

// Client calls the control plane for the bastion.
type Client struct {
	base    *url.URL
	token   func() (string, error)
	http    *http.Client
	logger  *slog.Logger
	timeout time.Duration
}

// New checks cfg and builds a client.
func New(cfg Config) (*Client, error) {
	base, err := url.Parse(cfg.BaseURL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" || base.User != nil {
		return nil, errors.New("control plane URL must be http(s)://host[:port] with no credentials")
	}
	if cfg.Token == nil {
		return nil, errNoToken
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		// No proxy from the environment: the token and the host key go straight to the control plane.
		transport := http.DefaultTransport.(*http.Transport).Clone()
		transport.Proxy = nil
		httpClient = &http.Client{Timeout: defaultCallTimeout, Transport: transport}
	}
	// A redirect could carry the token elsewhere; the control plane never sends one.
	refusing := *httpClient
	refusing.CheckRedirect = func(*http.Request, []*http.Request) error { return errNotFollowing }
	logger := cfg.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return &Client{base: base, token: cfg.Token, http: &refusing, logger: logger, timeout: defaultCallTimeout}, nil
}

// FileToken reads the token from path on every call, so a rotated file is
// picked up without a restart.
func FileToken(path string) func() (string, error) {
	return func() (string, error) {
		file, err := os.Open(path)
		if err != nil {
			return "", errNoToken
		}
		defer file.Close()
		raw, err := io.ReadAll(io.LimitReader(file, maxTokenBytes+1))
		if err != nil || len(raw) > maxTokenBytes {
			return "", errNoToken
		}
		return strings.TrimSpace(string(raw)), nil
	}
}

// bearer is the token as a header value, or an error for one that is empty
// or spans lines.
func (c *Client) bearer() (string, error) {
	raw, err := c.token()
	if err != nil {
		return "", errNoToken
	}
	token := strings.TrimSpace(raw)
	if token == "" || strings.ContainsAny(token, "\r\n\t ") {
		return "", errNoToken
	}
	return "Bearer " + token, nil
}

// call sends one request and decodes a 200 answer of at most limit bytes
// into out. Anything else is an error naming the path and status only.
func (c *Client) call(ctx context.Context, method, path string, query url.Values, in any, limit int64, out any) error {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	authorization, err := c.bearer()
	if err != nil {
		return err
	}
	req, err := c.newRequest(ctx, method, path, query, in)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", authorization)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf(callFailed, path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("control plane %s: status %d", path, resp.StatusCode)
	}
	return decodeBounded(resp.Body, limit, out)
}

func (c *Client) newRequest(ctx context.Context, method, path string, query url.Values, in any) (*http.Request, error) {
	target := c.base.JoinPath(path)
	target.RawQuery = query.Encode()
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return nil, fmt.Errorf(callFailed, path, err)
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), body)
	if err != nil {
		return nil, fmt.Errorf(callFailed, path, err)
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

// decodeBounded reads one JSON value of at most limit bytes and nothing after it.
func decodeBounded(body io.Reader, limit int64, out any) error {
	raw, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return errUnreadable
	}
	if int64(len(raw)) > limit {
		return errTooLarge
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if err := decoder.Decode(out); err != nil {
		return errUnreadable
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return errUnreadable
	}
	return nil
}
