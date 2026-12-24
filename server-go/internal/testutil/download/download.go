// Package download fetches what live tests need from the internet. A download that broke off is
// tried three times; a wrong answer such as 404 fails at once.
package download

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path"
	"regexp"
	"syscall"
	"testing"
	"time"
)

// retryWaits are the pauses before the second and the third try.
var retryWaits = []time.Duration{2 * time.Second, 5 * time.Second}

// manifestTimeout bounds one try, so a server that stops answering counts as broken off.
const manifestTimeout = time.Minute

// Helm reports an HTTP status only in the text: "failed to fetch <url> : 502 Bad Gateway".
var busyInText = regexp.MustCompile(`failed to fetch \S+ : (429|5\d\d) `)

type statusError struct {
	url  string
	code int
}

func (e *statusError) Error() string {
	return fmt.Sprintf("GET %s: HTTP %d %s", e.url, e.code, http.StatusText(e.code))
}

// Retry runs fetch, and again while what it returns says the download broke off.
func Retry(fetch func() error, sleep func(time.Duration)) error {
	err := fetch()
	for _, wait := range retryWaits {
		if err == nil || !brokeOff(err) {
			break
		}
		sleep(wait)
		err = fetch()
	}
	return err
}

// brokeOff reports whether another try can get a different result.
func brokeOff(err error) bool {
	var status *statusError
	if errors.As(err, &status) {
		return status.code == http.StatusTooManyRequests || status.code >= http.StatusInternalServerError
	}
	var network net.Error
	return errors.As(err, &network) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, syscall.ECONNRESET) ||
		busyInText.MatchString(err.Error())
}

// Manifest downloads a manifest and returns its text.
func Manifest(t testing.TB, url string) string {
	t.Helper()
	body, err := manifest(url, time.Sleep)
	if err != nil {
		t.Fatalf("download manifest: %v", err)
	}
	return body
}

// Container is what ManifestInto writes into.
type Container interface {
	CopyToContainer(ctx context.Context, content []byte, path string, mode int64) error
}

// ManifestInto downloads a manifest into the container and returns the path to apply.
func ManifestInto(ctx context.Context, t testing.TB, container Container, url string) string {
	t.Helper()
	target := "/tmp/" + path.Base(url)
	if err := container.CopyToContainer(ctx, []byte(Manifest(t, url)), target, 0o644); err != nil {
		t.Fatalf("copy %s: %v", target, err)
	}
	return target
}

func manifest(url string, sleep func(time.Duration)) (string, error) {
	client := &http.Client{Timeout: manifestTimeout}
	var body []byte
	err := Retry(func() error {
		response, err := client.Get(url)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusOK {
			return &statusError{url: url, code: response.StatusCode}
		}
		body, err = io.ReadAll(response.Body)
		return err
	}, sleep)
	return string(body), err
}
