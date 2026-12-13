package service

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
)

// tarEndBlocks is the end of a tar: two zero blocks of 512 bytes.
const tarEndBlocks = 1024

// errTarIncomplete is a stream that is not a whole tar: it stops inside an entry or before the end blocks.
var errTarIncomplete = errors.New("the tar stream is incomplete: it ends before its end blocks")

// tarCheck passes a tar on to dst and reads it as it goes, so a stream that stops early is found out when it ends and
// never stored as a whole backup. The tar reader alone takes a stream cut between two entries for a finished tar,
// so the end blocks are required as well.
type tarCheck struct {
	dst    io.Writer
	feed   *io.PipeWriter
	read   chan error
	tail   []byte
	failed error
}

func newTarCheck(dst io.Writer) *tarCheck {
	pr, pw := io.Pipe()
	check := &tarCheck{dst: dst, feed: pw, read: make(chan error, 1)}
	go func() {
		err := readWholeTar(pr)
		pr.CloseWithError(err)
		check.read <- err
	}()
	return check
}

func readWholeTar(r io.Reader) error {
	reader := tar.NewReader(r)
	for {
		if _, err := reader.Next(); errors.Is(err, io.EOF) {
			// The padding after the end blocks is read to the end, or the writer behind us would block.
			_, err := io.Copy(io.Discard, r)
			return err
		} else if err != nil {
			return fmt.Errorf("%w: read the tar: %w", errTarIncomplete, err)
		}
	}
}

func (c *tarCheck) Write(p []byte) (int, error) {
	if c.failed != nil {
		return 0, c.failed
	}
	if _, err := c.dst.Write(p); err != nil {
		c.failed = err
		return 0, err
	}
	c.tail = append(c.tail, p...)
	if len(c.tail) > tarEndBlocks {
		c.tail = c.tail[len(c.tail)-tarEndBlocks:]
	}
	if _, err := c.feed.Write(p); err != nil {
		c.failed = err
		return 0, err
	}
	return len(p), nil
}

// finish says whether what was written is a whole tar.
func (c *tarCheck) finish() error {
	if c.failed != nil {
		return c.failed
	}
	c.feed.Close()
	if err := <-c.read; err != nil {
		return err
	}
	if len(c.tail) < tarEndBlocks || !bytes.Equal(c.tail, make([]byte, tarEndBlocks)) {
		return errTarIncomplete
	}
	return nil
}

// abandon stops the reader of a stream that failed before its end.
func (c *tarCheck) abandon() {
	c.feed.CloseWithError(errTarIncomplete)
	<-c.read
}

// capWriter passes bytes on until limit, and fails the stream past it.
type capWriter struct {
	dst  io.Writer
	left int64
	err  error
}

func (c *capWriter) Write(p []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}
	if int64(len(p)) > c.left {
		c.err = errHeldBackupTooBig
		return 0, c.err
	}
	n, err := c.dst.Write(p)
	c.left -= int64(n)
	if err != nil {
		c.err = err
	}
	return n, err
}
