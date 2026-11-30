package service

import (
	"archive/tar"
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// A DocumentDB project's export is one tar (EXC-531): the project database's
// dump at the top, and the documents under mongo/ in mongodump's directory
// layout, so `tar x` then `mongorestore --dir mongo` imports them back.
//
// A tar header needs each file's size first, so the database dump and each
// collection pass through a temp file private to the request, removed before
// the export returns. The tar itself streams straight to the client.

const (
	bundleExtension = ".tar"
	bundleMongoDir  = "mongo"
)

// writeDocumentBundle streams the tar into w.
func (s *SnapshotService) writeDocumentBundle(ctx context.Context, inst *domain.DatabaseInstance, command []string, dumpName string, w io.Writer) error {
	archive := tar.NewWriter(w)
	sink := &tarSink{archive: archive}
	err := sink.add(dumpName, func(out io.Writer) error {
		return s.streamDump(ctx, inst, command, out)
	})
	if err == nil {
		err = s.documents.DumpDocuments(ctx, inst.ProjectID, sink)
	}
	if closeErr := archive.Close(); err == nil {
		err = closeErr
	}
	return err
}

// tarSink adds each dumped file under mongo/.
type tarSink struct{ archive *tar.Writer }

func (t *tarSink) WriteFile(name string, write func(io.Writer) error) error {
	return t.add(path.Join(bundleMongoDir, name), write)
}

// add spools write's output to a request-private temp file, then copies it
// into the tar under entry.
func (t *tarSink) add(entry string, write func(io.Writer) error) error {
	scratch, err := os.CreateTemp("", ".snapshot-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(scratch.Name()) }()
	defer func() { _ = scratch.Close() }()
	if err := write(scratch); err != nil {
		return fmt.Errorf("dump %s: %w", entry, err)
	}
	size, err := scratch.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	if _, err := scratch.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return writeTarEntry(t.archive, entry, size, func(w io.Writer) error {
		_, err := io.Copy(w, scratch)
		return err
	})
}

func writeTarEntry(archive *tar.Writer, name string, size int64, write func(io.Writer) error) error {
	header := &tar.Header{Name: name, Mode: 0644, Size: size, ModTime: time.Now(), Typeflag: tar.TypeReg}
	if err := archive.WriteHeader(header); err != nil {
		return fmt.Errorf("add %s: %w", name, err)
	}
	return write(archive)
}
