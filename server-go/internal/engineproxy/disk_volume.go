package engineproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"path"
	"slices"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/logsafe"
)

// WithDiskDirs keeps each app disk's volume in a directory of its own under the disks' root.
func (h *Handler) WithDiskDirs(disks *DiskDirs) *Handler {
	h.disks = disks
	return h
}

// serveDiskVolume forwards an app disk's volume create with its directory made first (and taken away
// again when the engine refuses), and a volume delete with the directory removed once the engine has
// removed the volume. handled is false for any other call. The request has been authorised.
func (h *Handler) serveDiskVolume(w http.ResponseWriter, r *http.Request) bool {
	api := stripVersion(r.URL.Path)
	switch {
	case r.Method == http.MethodPost && api == "/volumes/create":
		return h.createDiskVolume(w, r)
	case r.Method == http.MethodDelete && strings.HasPrefix(api, "/volumes/"):
		name := path.Base(api)
		// Before the client is told, so an answer of success means the directory is gone.
		recorder := &statusRecorder{ResponseWriter: w, before: func(status int) {
			if succeeded(status) {
				h.removeDiskDir(name)
			}
		}}
		h.forward.ServeHTTP(recorder, r)
		return true
	}
	return false
}

func (h *Handler) createDiskVolume(w http.ResponseWriter, r *http.Request) bool {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		h.refuse(w, r, err)
		return true
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	var create map[string]any
	if json.Unmarshal(body, &create) != nil || !isAppDiskCreate(create) {
		return false
	}
	name, _ := create["Name"].(string)
	if err := h.disks.Create(name); err != nil {
		h.refuse(w, r, err)
		return true
	}
	recorder := &statusRecorder{ResponseWriter: w, before: func(status int) {
		if !succeeded(status) {
			h.removeDiskDir(name)
		}
	}}
	h.forward.ServeHTTP(recorder, r)
	return true
}

func (h *Handler) removeDiskDir(name string) {
	if err := h.disks.Remove(name); err != nil {
		log.Printf("engine-proxy: %v", err)
	}
}

// statusRecorder notes the status the engine answered, and passes everything through.
type statusRecorder struct {
	http.ResponseWriter
	status int
	// before runs once with the status, before the client gets it.
	before func(status int)
}

func (s *statusRecorder) WriteHeader(code int) {
	s.note(code)
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(data []byte) (int, error) {
	s.note(http.StatusOK)
	return s.ResponseWriter.Write(data)
}

func (s *statusRecorder) note(code int) {
	if s.status != 0 {
		return
	}
	s.status = code
	s.before(code)
}

func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func succeeded(status int) bool { return status >= 200 && status < 300 }

// SweepDiskDirs removes the empty directories left by a create or delete that did not finish. A
// directory that holds data stays, and so does every directory when the engine cannot say whether
// its volume exists.
func (h *Handler) SweepDiskDirs(ctx context.Context) error {
	exists := func(name string) bool {
		var volume struct{ Name string }
		err := h.inspect(ctx, "/volumes/"+name, &volume)
		return !errors.Is(err, errNoSuchThing)
	}
	withData, err := h.disks.RemoveOrphans(exists)
	for _, name := range withData {
		log.Printf("engine-proxy: the directory of app disk %s holds data and has no volume; left in place", logsafe.Value(name))
	}
	return err
}

// EngineUsernsRemapped asks the engine whether it remaps user ids, in which case a directory owned
// by this proxy would not be writable by the engine's containers.
func (h *Handler) EngineUsernsRemapped(ctx context.Context) (bool, error) {
	var info struct{ SecurityOptions []string }
	if err := h.inspect(ctx, infoPath, &info); err != nil {
		return false, err
	}
	return slices.Contains(info.SecurityOptions, "name=userns"), nil
}
