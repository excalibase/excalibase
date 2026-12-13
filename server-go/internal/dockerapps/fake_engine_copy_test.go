package dockerapps

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"path"
	"slices"
	"strings"

	"github.com/containerd/errdefs"
	"github.com/docker/docker/api/types/container"
)

// CopyFromContainer answers the files of the volume mounted at or above srcPath as a tar, entries relative to the mount.
func (f *fakeEngine) CopyFromContainer(_ context.Context, id, srcPath string) (io.ReadCloser, container.PathStat, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.archiveReads = append(f.archiveReads, srcPath)
	if f.failArchive != nil {
		return nil, container.PathStat{}, f.failArchive
	}
	c, err := f.find(id)
	if err != nil {
		return nil, container.PathStat{}, err
	}
	if f.beforeArchive != nil {
		f.beforeArchive(c)
	}
	mounted, ok := c.volumeMountAt(strings.TrimSuffix(srcPath, "/."))
	if !ok {
		return nil, container.PathStat{}, errdefs.ErrNotFound.WithMessage("no such path " + srcPath)
	}
	var buf bytes.Buffer
	writer := tar.NewWriter(&buf)
	names := make([]string, 0, len(f.volumeFiles[mounted.Source]))
	for name := range f.volumeFiles[mounted.Source] {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		body := f.volumeFiles[mounted.Source][name]
		if err := writer.WriteHeader(&tar.Header{Name: "./" + path.Base(name), Mode: 0o644, Size: int64(len(body))}); err != nil {
			return nil, container.PathStat{}, err
		}
		_, _ = writer.Write(body)
	}
	_ = writer.Close()
	return io.NopCloser(&buf), container.PathStat{}, nil
}

func (f *fakeEngine) CopyToContainer(_ context.Context, id, dst string, content io.Reader, _ container.CopyToContainerOptions) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failCopy {
		return errdefs.ErrUnavailable.WithMessage("copy failed")
	}
	c, err := f.find(id)
	if err != nil {
		return err
	}
	reader := tar.NewReader(content)
	for {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		body, _ := io.ReadAll(reader)
		if err := f.storeCopied(c, dst, strings.TrimSuffix(dst, "/")+"/"+header.Name, body); err != nil {
			return err
		}
		if m, ok := c.volumeMountAt(dst); ok {
			if f.copiedMeta == nil {
				f.copiedMeta = map[string]copiedFile{}
			}
			f.copiedMeta[m.Source] = copiedFile{mode: header.Mode, uid: header.Uid}
		}
	}
}

// storeCopied is where the engine puts a copied file: into a writable volume mounted at dst, else the
// container's own layer, which a read-only root refuses.
