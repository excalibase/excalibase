// Package waker is the waker on every server (EXC-995): it listens on the
// public ports of the server's sleeping databases, holds a client that
// arrives, has the control plane wake the database, and hands the connection
// over to it.
package waker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/wakerapi"
)

var (
	// ErrWait: the database cannot wake yet; ask again.
	ErrWait = errors.New("waker: the database cannot wake yet")
	// ErrGone: no database sleeps on the port any more.
	ErrGone = errors.New("waker: no database sleeps on this port")
)

// ControlPlane is what the waker asks of the control plane.
type ControlPlane interface {
	Routes(ctx context.Context, listening []int) ([]int, error)
	Wake(ctx context.Context, port int) (string, error)
}

// HTTPControlPlane calls the control plane's internal listener with the
// waker's projected token, read afresh each call because the kubelet rotates it.
type HTTPControlPlane struct {
	base      string
	tokenFile string
	client    *http.Client
}

// NewHTTPControlPlane returns the client.
func NewHTTPControlPlane(base, tokenFile string, client *http.Client) *HTTPControlPlane {
	return &HTTPControlPlane{base: strings.TrimRight(base, "/"), tokenFile: tokenFile, client: client}
}

// Routes reports the ports listened on and returns the ports routed here.
func (c *HTTPControlPlane) Routes(ctx context.Context, listening []int) ([]int, error) {
	var answer wakerapi.RoutesResponse
	status, err := c.post(ctx, wakerapi.RoutesPath, wakerapi.RoutesRequest{Listening: listening}, &answer)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("waker: routes answered %d", status)
	}
	return answer.Ports, nil
}

// Wake asks for the database on port and returns where it answers.
func (c *HTTPControlPlane) Wake(ctx context.Context, port int) (string, error) {
	var answer wakerapi.WakeResponse
	status, err := c.post(ctx, wakerapi.WakePath, wakerapi.WakeRequest{Port: port}, &answer)
	if err != nil {
		return "", err
	}
	switch status {
	case http.StatusOK:
		if answer.Address == "" {
			return "", errors.New("waker: the wake named no address")
		}
		return answer.Address, nil
	case http.StatusServiceUnavailable:
		return "", ErrWait
	case http.StatusNotFound:
		return "", ErrGone
	}
	return "", fmt.Errorf("waker: wake answered %d: %s", status, answer.Error)
}

func (c *HTTPControlPlane) post(ctx context.Context, path string, body, answer any) (int, error) {
	token, err := os.ReadFile(c.tokenFile)
	if err != nil {
		return 0, fmt.Errorf("waker: read the token: %w", err)
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(payload))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(token)))
	resp, err := c.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(answer); err != nil && resp.StatusCode == http.StatusOK {
		return 0, fmt.Errorf("waker: read the answer: %w", err)
	}
	return resp.StatusCode, nil
}
