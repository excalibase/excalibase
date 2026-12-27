package service

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/excalibase/provisioning-poc/internal/provisioner"
)

// A shipped binlog counts only once what the store holds of it is read back and is all of the
// server's file (EXC-1283): a stream out of a pod can end early and still report success.

const (
	readBackFailed      = "read back %s: %w"
	mysqlStoreCallLimit = 30 * time.Second
	// mysqlStallLimit is how long a transfer may stand still; a large file takes as long as it takes.
	mysqlStallLimit = 3 * time.Minute
	// mysqlStatementLimit bounds one statement batch on a pod.
	mysqlStatementLimit = 5 * time.Minute
)

// binlogSizes reads SHOW BINARY LOGS: each file and its size.
func binlogSizes(out string) map[string]int64 {
	sizes := map[string]int64{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if fields := strings.Split(line, "\t"); len(fields) > 1 {
			if size, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
				sizes[fields[0]] = size
			}
		}
	}
	return sizes
}

// podFile is a file in a pod that no longer changes.
type podFile struct {
	path string
	size int64
}

// readPodFile streams file into dst, all of it: what a read leaves out is read again until every
// byte is there or a read brings nothing.
func (a *MySQLBackupAdapter) readPodFile(ctx context.Context, target mysqlShipTarget, file podFile, dst io.Writer) error {
	read := &byteCounter{w: dst}
	for read.n < file.size {
		before := read.n
		cmd := []string{"tail", "-c", "+" + strconv.FormatInt(before+1, 10), file.path}
		if err := a.streamer.StreamExecInPod(ctx, target.namespace, target.pod, provisioner.MOCOMySQLContainer, cmd, nil, read); err != nil {
			return err
		}
		if read.n == before {
			break
		}
	}
	if read.n != file.size {
		return fmt.Errorf("read %d of %d bytes", read.n, file.size)
	}
	return nil
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

type byteCounter struct {
	w io.Writer
	n int64
}

func (c *byteCounter) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

var errStoodStill = errors.New("the transfer stood still")

// shipFile streams one file out of the pod, gzipped, into key, and reads it back. A short file is
// removed; one that cannot be read back stays, uncounted, and is sent again on the next pass.
func (a *MySQLBackupAdapter) shipFile(ctx context.Context, target mysqlShipTarget, file podFile, key string) error {
	// A store that gives up must end the read in the pod too: it would wait for ever to be read.
	reading, stopReading := context.WithCancel(ctx)
	defer stopReading()
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		compressed := gzip.NewWriter(writer)
		err := a.readPodFile(reading, target, file, compressed)
		err = errors.Join(err, compressed.Close())
		writer.CloseWithError(err)
		done <- err
	}()
	// Nothing arriving from the pod leaves the upload waiting in a read, which only closing the
	// pipe ends.
	watched := a.watchUpload(reader, stopReading)
	_, uploadErr := target.objects.Upload(ctx, target.bucket, key, watched)
	watched.watch.Stop()
	_ = reader.CloseWithError(uploadErr)
	if uploadErr != nil {
		stopReading()
		<-done
		return fmt.Errorf("upload %s: %w", key, watched.why(uploadErr))
	}
	if err := <-done; err != nil {
		return fmt.Errorf("read %s on %s: %w", file.path, target.pod, err)
	}
	stored, err := storedSize(ctx, target.objects, target.bucket, key)
	if err != nil {
		return err
	}
	if stored != file.size {
		short := fmt.Errorf("the store holds %d of %d bytes of %s", stored, file.size, key)
		return errors.Join(short, target.objects.DeleteKeys(ctx, target.bucket, []string{key}))
	}
	return nil
}

// uploadWatch gives up an upload that stands still, and remembers on which side.
type uploadWatch struct {
	movingReader
	// waiting is set while the store waits for the pod's next bytes.
	waiting atomic.Bool
	stood   atomic.Pointer[error]
}

func (a *MySQLBackupAdapter) watchUpload(reader *io.PipeReader, stopReading context.CancelFunc) *uploadWatch {
	limit := a.stallLimit()
	w := &uploadWatch{movingReader: movingReader{r: reader, limit: limit}}
	w.watch = time.AfterFunc(limit, func() {
		side := "the store took nothing"
		if w.waiting.Load() {
			side = "the pod sent nothing"
		}
		stood := fmt.Errorf("%w for %s: %s", errStoodStill, limit, side)
		w.stood.Store(&stood)
		stopReading()
		// A read of a closed pipe answers only that it is closed: the reason is kept here.
		_ = reader.CloseWithError(stood)
	})
	return w
}

func (w *uploadWatch) Read(p []byte) (int, error) {
	w.waiting.Store(true)
	defer w.waiting.Store(false)
	return w.movingReader.Read(p)
}

// why is the upload's error, led by the standing still that caused it where one did.
func (w *uploadWatch) why(uploadErr error) error {
	if stood := w.stood.Load(); stood != nil {
		return fmt.Errorf("%w (%w)", *stood, uploadErr)
	}
	return uploadErr
}

// storedSize is the uncompressed size of what the store holds at key. The read
// also measures the file's statements for a later restore (EXC-1289), which
// never fails it: a restore measures what has no record.
func storedSize(ctx context.Context, objects objectReadWriter, bucket, key string) (int64, error) {
	body, err := objects.Download(ctx, bucket, key)
	if err != nil {
		return 0, fmt.Errorf(readBackFailed, key, err)
	}
	defer body.Close()
	packed := &countingReader{r: body}
	unpacked, err := gzip.NewReader(packed)
	if err != nil {
		return 0, fmt.Errorf(readBackFailed, key, err)
	}
	size := &byteCounter{w: io.Discard}
	read := io.TeeReader(unpacked, size)
	record, scanErr := scanReplayRecord(read)
	// What the scan did not read is counted all the same.
	if _, err := io.Copy(io.Discard, read); err != nil {
		return 0, fmt.Errorf(readBackFailed, key, err)
	}
	if scanErr == nil {
		record.Size = packed.n
		keepRecord(ctx, objects, bucket, shippedRecordKey(key), record)
	}
	return size.n, nil
}

// boundedStore gives every store call of a ship a limit, so a store that stops answering cannot
// hold a project for ever: a fixed one for a listing or a delete, and for a transfer a limit on
// standing still.
type boundedStore struct {
	mysqlObjectStore
	call, stall time.Duration
}

func (a *MySQLBackupAdapter) bounded(objects mysqlObjectStore) mysqlObjectStore {
	return boundedStore{mysqlObjectStore: objects, call: mysqlStoreCallLimit, stall: a.stallLimit()}
}

func (a *MySQLBackupAdapter) stallLimit() time.Duration {
	if a.storeStallLimit > 0 {
		return a.storeStallLimit
	}
	return mysqlStallLimit
}

func (s boundedStore) ListKeys(ctx context.Context, bucket, prefix, token string, maxKeys int32) ([]string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, s.call)
	defer cancel()
	return s.mysqlObjectStore.ListKeys(ctx, bucket, prefix, token, maxKeys)
}

func (s boundedStore) DeleteKeys(ctx context.Context, bucket string, keys []string) error {
	ctx, cancel := context.WithTimeout(ctx, s.call)
	defer cancel()
	return s.mysqlObjectStore.DeleteKeys(ctx, bucket, keys)
}

func (s boundedStore) Upload(ctx context.Context, bucket, key string, body io.Reader) (int64, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	watch := time.AfterFunc(s.stall, cancel)
	defer watch.Stop()
	return s.mysqlObjectStore.Upload(ctx, bucket, key, &movingReader{r: body, watch: watch, limit: s.stall})
}

// Download's limit runs until the body is closed.
func (s boundedStore) Download(ctx context.Context, bucket, key string) (io.ReadCloser, error) {
	ctx, cancel := context.WithCancel(ctx)
	watch := time.AfterFunc(s.stall, cancel)
	body, err := s.mysqlObjectStore.Download(ctx, bucket, key)
	if err != nil {
		watch.Stop()
		cancel()
		return nil, err
	}
	return &watchedBody{movingReader: movingReader{r: body, watch: watch, limit: s.stall}, body: body, cancel: cancel}, nil
}

// movingReader puts off its watch for as long as bytes keep arriving.
type movingReader struct {
	r     io.Reader
	watch *time.Timer
	limit time.Duration
}

func (m *movingReader) Read(p []byte) (int, error) {
	n, err := m.r.Read(p)
	if n > 0 {
		m.watch.Reset(m.limit)
	}
	return n, err
}

type watchedBody struct {
	movingReader
	body   io.Closer
	cancel context.CancelFunc
}

func (w *watchedBody) Close() error {
	w.watch.Stop()
	defer w.cancel()
	return w.body.Close()
}
