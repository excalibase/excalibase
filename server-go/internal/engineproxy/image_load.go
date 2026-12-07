package engineproxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"slices"
	"strings"
	"time"
)

// imageLoadPath is the one engine call that takes an image in without a pull: a git-built image (EXC-677).
const imageLoadPath = "/images/load"

// The header a load is sent and answered with, and the type of the answer.
const (
	contentTypeHeader = "Content-Type"
	jsonMediaType     = "application/json"
)

// maxConcurrentLoads bounds the image loads streaming at once; DefaultImageLoadTimeout is one load's whole time,
// generous for the largest image over a local socket, and what cuts off a sender that stalls.
const (
	maxConcurrentLoads      = 2
	DefaultImageLoadTimeout = 30 * time.Minute
)

// WithImageLoadTimeout sets how long one image load may take, its body included.
func (h *Handler) WithImageLoadTimeout(timeout time.Duration) *Handler {
	if timeout > 0 {
		h.loadTimeout = timeout
	}
	return h
}

// maxLoadAnswer bounds what the proxy reads of the engine's answer to a quiet load.
const maxLoadAnswer = 64 << 10

// containerdSnapshotter is the driver type /info reports on Docker's containerd image store, where an image's id
// is its manifest's digest; on the engine's own store it is the config's.
const containerdSnapshotter = "io.containerd.snapshotter.v1"

// serveImageLoad answers POST /images/load: the archive is checked as it passes (load_archive.go), at most
// ImageLoadMax bytes, and the load is answered only once the engine reports exactly the id the archive's
// verified digests give its image. It reports whether it answered.
func (h *Handler) serveImageLoad(w http.ResponseWriter, r *http.Request) bool {
	// A path authorize would call not canonical is left to it, and refused there.
	if r.Method != http.MethodPost || r.URL.RawPath != "" || path.Clean(r.URL.Path) != r.URL.Path || stripVersion(r.URL.Path) != imageLoadPath {
		return false
	}
	id, err := h.loadImage(r)
	if err != nil {
		h.refuse(w, r, err)
		return true
	}
	w.Header().Set(contentTypeHeader, jsonMediaType)
	_, _ = fmt.Fprintf(w, "{\"stream\":\"Loaded image ID: %s\\n\"}\n", id)
	return true
}

func (h *Handler) loadImage(r *http.Request) (string, error) {
	limit := h.policy.ImageLoadMax
	if limit <= 0 {
		return "", refuse("image loads are off on this host")
	}
	if r.ContentLength > limit {
		return "", refuse("the image archive is larger than %d bytes", limit)
	}
	if err := checkLoadQuery(r.URL.Query()); err != nil {
		return "", err
	}
	release, err := h.takeLoadSlot(r.Context())
	if err != nil {
		return "", err
	}
	defer release()
	containerdStore, err := h.engineUsesContainerdStore(r.Context())
	if err != nil {
		return "", err
	}
	archive, answer, err := h.forwardLoadInTime(r, limit, !containerdStore)
	if err != nil {
		return "", err
	}
	loaded, err := loadedImageID(answer)
	if err != nil {
		return "", err
	}
	want := archive.config
	if containerdStore {
		want = archive.manifest
	}
	if loaded != want {
		return "", refuse("the engine loaded %s, not %s, the image the archive's verified digests name", loaded, want)
	}
	return loaded, nil
}

// checkLoadQuery admits only quiet: a load names no image, and platform or anything else changes what is loaded.
func checkLoadQuery(query url.Values) error {
	for key, values := range query {
		if key != "quiet" || !slices.Equal(values, []string{"1"}) && !slices.Equal(values, []string{"true"}) {
			return refuse("an image load takes only quiet=1, not %q", key)
		}
	}
	return nil
}

// takeLoadSlot waits as long as a checked body would for one of the few load slots, or answers busy.
func (h *Handler) takeLoadSlot(ctx context.Context) (func(), error) {
	timer := time.NewTimer(h.bodyCheckWait)
	defer timer.Stop()
	select {
	case h.loadSlots <- struct{}{}:
		return func() { <-h.loadSlots }, nil
	case <-timer.C:
		return nil, fmt.Errorf("%w: image loads", errBusy)
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// forwardLoadInTime gives the whole load, body and engine both, loadTimeout: the connection's read deadline
// unblocks a sender that stalls, and the context ends the engine's side.
func (h *Handler) forwardLoadInTime(r *http.Request, limit int64, dockerManifest bool) (loadedArchive, []byte, error) {
	ctx, cancel := context.WithTimeout(r.Context(), h.loadTimeout)
	defer cancel()
	control, _ := r.Context().Value(responseControlKey{}).(*http.ResponseController)
	if control != nil && control.SetReadDeadline(time.Now().Add(h.loadTimeout)) == nil {
		defer func() { _ = control.SetReadDeadline(time.Time{}) }()
	}
	archive, answer, err := h.forwardLoad(r.WithContext(ctx), limit, dockerManifest)
	if err != nil && (errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		return archive, nil, fmt.Errorf("%w: the image load took longer than %s", errSlowBody, h.loadTimeout)
	}
	return archive, answer, err
}

// forwardLoad streams the checked archive to the engine and reads its whole answer; a check that fails cuts the
// stream, so the engine's load fails with it.
func (h *Handler) forwardLoad(r *http.Request, limit int64, dockerManifest bool) (loadedArchive, []byte, error) {
	reader, writer := io.Pipe()
	type checked struct {
		archive loadedArchive
		err     error
	}
	done := make(chan checked, 1)
	go func() {
		archive, err := copyLoadArchive(writer, r.Body, limit, dockerManifest)
		_ = writer.CloseWithError(err)
		done <- checked{archive, err}
	}()
	answer, status, sendErr := h.sendLoad(r.Context(), r.URL.Path, reader)
	_ = reader.CloseWithError(io.ErrClosedPipe)
	result := <-done
	switch {
	case result.err != nil && !errors.Is(result.err, io.ErrClosedPipe):
		return result.archive, nil, result.err
	case sendErr != nil:
		return result.archive, nil, sendErr
	case status != http.StatusOK:
		return result.archive, nil, fmt.Errorf("the engine answered the load %d: %s", status, strings.TrimSpace(string(answer)))
	case result.err != nil:
		return result.archive, nil, result.err
	}
	return result.archive, answer, nil
}

func (h *Handler) sendLoad(ctx context.Context, apiPath string, body io.Reader) ([]byte, int, error) {
	target := *h.target
	target.Path, target.RawQuery = apiPath, "quiet=1"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.String(), body)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set(contentTypeHeader, "application/x-tar")
	resp, err := h.transport.RoundTrip(req)
	if err != nil {
		return nil, 0, fmt.Errorf("load into the engine: %w", err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, maxLoadAnswer))
	if err != nil {
		return nil, 0, fmt.Errorf("read the engine's answer to the load: %w", err)
	}
	return answer, resp.StatusCode, nil
}

// engineUsesContainerdStore reads /info: on Docker's containerd image store an image's id is its manifest's digest.
func (h *Handler) engineUsesContainerdStore(ctx context.Context) (bool, error) {
	var info struct {
		DriverStatus [][2]string
	}
	if err := h.inspect(ctx, infoPath, &info); err != nil {
		return false, fmt.Errorf("reading the engine's info: %w", err)
	}
	for _, pair := range info.DriverStatus {
		if pair[0] == "driver-type" && pair[1] == containerdSnapshotter {
			return true, nil
		}
	}
	return false, nil
}

// CheckNotBuiltImageName refuses an image named on the platform's registry of built images, by tag or by digest:
// such an image reaches the engine only through a checked load, and runs by the id the load reported.
func (p Policy) CheckNotBuiltImageName(image string) error {
	host, _, found := strings.Cut(strings.ToLower(image), "/")
	if !found || !strings.ContainsAny(host, ".:") && host != "localhost" && !slices.Contains(p.BuiltImageRegistries, host) {
		return nil
	}
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	if slices.Contains(p.BuiltImageRegistries, strings.TrimSuffix(host, ".")) {
		return refuse("%q is on the platform's registry of built images: a built image is loaded and runs by its id (sha256:...), never by name", image)
	}
	return nil
}
