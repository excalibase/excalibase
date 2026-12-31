// Package mysqlbinlog measures the changes a MySQL binary log holds, without
// holding the log in memory.
package mysqlbinlog

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/klauspost/compress/zstd"
)

const (
	eventHeader = 19

	eventQuery    = 2
	eventTableMap = 19
	eventGTID     = 33
	eventPayload  = 40
	// eventTaggedGTID is a transaction whose number carries a tag; when it was committed is not read.
	eventTaggedGTID = 42

	// gtidCommitAt is where a GTID event's body holds its commit time, 7
	// bytes of microseconds whose top bit says an original time follows.
	gtidCommitAt = 42
	gtidRead     = gtidCommitAt + 7
	gtidTimes    = gtidRead + 7
	// rowsFlagsAt is where a rows event's body holds its flags, after the table id.
	rowsFlagsAt  = 6
	statementEnd = 1

	payloadEnd         = 0
	payloadSize        = 1
	payloadCompression = 2
	compressionZstd    = 0
	compressionNone    = 255
	// maxWindow bounds what unpacking holds; mysqld packs with far less.
	maxWindow = 64 << 20
)

var magic = [4]byte{0xfe, 'b', 'i', 'n'}

// errCut is a log that ends inside an event.
var errCut = errors.New("the binary log ends inside an event")

// Statement is one changing statement as a replay applies it: every row event
// it wrote goes to the server at once, however large.
type Statement struct {
	// Bytes is the size of its events, unpacked.
	Bytes int64
	// At is the time of its transaction, which --stop-datetime is compared with.
	At time.Time
	// Committed is when its transaction committed, At when the log has no record of it.
	Committed time.Time
}

// Scan reads the binary log in r to its end, calls visit with each of its
// statements and adds its times to order. An error means the log was not read whole.
func Scan(r io.Reader, visit func(Statement), order *Order) error {
	in := bufio.NewReader(r)
	var start [4]byte
	if _, err := io.ReadFull(in, start[:]); err != nil || start != magic {
		return errors.New("not a binary log")
	}
	s := &scanner{visit: visit, order: order}
	if err := s.events(in, true); err != nil {
		return err
	}
	// Rows with no end of statement are measured all the same.
	if s.pending > 0 {
		s.statement(s.at, s.pending)
	}
	return nil
}

type scanner struct {
	visit func(Statement)
	order *Order
	at    time.Time
	// committed is when the server that wrote this log committed the transaction, by its own clock.
	committed time.Time
	// original is when the transaction was committed on the server it was made on; zero when the log does not say.
	original time.Time
	// pending is the bytes of the statement whose last event has not come.
	pending int64
}

// events reads events until in ends between two of them.
func (s *scanner) events(in io.Reader, packedAllowed bool) error {
	var header [eventHeader]byte
	for {
		if _, err := io.ReadFull(in, header[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return errCut
		}
		size := int64(binary.LittleEndian.Uint32(header[9:]))
		if size < eventHeader {
			return fmt.Errorf("an event of %d bytes is shorter than its header", size)
		}
		body := &io.LimitedReader{R: in, N: size - eventHeader}
		at := time.Unix(int64(binary.LittleEndian.Uint32(header[:])), 0).UTC()
		if err := s.event(header[4], at, size, body, packedAllowed); err != nil {
			return err
		}
		if _, err := io.Copy(io.Discard, body); err != nil || body.N > 0 {
			return errCut
		}
		s.times(header[4], at)
	}
}

// times notes the time an event bears. One of the log itself changes nothing.
func (s *scanner) times(kind byte, at time.Time) {
	if kind == eventFormat {
		return
	}
	s.order.bears(at)
	switch kind {
	case eventStop, eventRotate, eventHeartbeat, eventEarlierSets:
	default:
		if !s.original.IsZero() {
			s.order.committed(s.original, maxGaps)
		}
	}
}

func (s *scanner) event(kind byte, at time.Time, size int64, body io.Reader, packedAllowed bool) error {
	switch {
	case kind == eventGTID:
		return s.transaction(at, body)
	case kind == eventTaggedGTID:
		s.original = time.Time{}
	case kind == eventPayload && packedAllowed:
		return s.packed(body)
	case kind == eventQuery:
		s.statement(at, size)
	case kind == eventTableMap:
		s.pending += size
	case isRows(kind):
		return s.rows(at, size, body)
	}
	return nil
}

// isRows is whether kind changes rows: versions 1 and 2, and partial updates.
func isRows(kind byte) bool {
	return kind >= 23 && kind <= 25 || kind >= 30 && kind <= 32 || kind == 39
}

func (s *scanner) transaction(at time.Time, body io.Reader) error {
	var fields [gtidTimes]byte
	n, err := io.ReadFull(body, fields[:])
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return errCut
	}
	s.at, s.committed = at, at
	if n >= gtidRead {
		s.committed = commitTime(fields[gtidCommitAt:])
		s.original = s.committed
		// A transaction taken over from another server bears that one's time too.
		if fields[gtidRead-1]&0x80 != 0 && n == gtidTimes {
			s.original = commitTime(fields[gtidRead:])
		}
	}
	return nil
}

// commitTime reads 7 bytes of microseconds below a flag, to the second.
func commitTime(field []byte) time.Time {
	var micros [8]byte
	copy(micros[:7], field)
	micros[6] &= 0x7f
	return time.Unix(int64(binary.LittleEndian.Uint64(micros[:])/1_000_000), 0).UTC()
}

func (s *scanner) rows(at time.Time, size int64, body io.Reader) error {
	var post [rowsFlagsAt + 2]byte
	if _, err := io.ReadFull(body, post[:]); err != nil {
		return errCut
	}
	s.pending += size
	if binary.LittleEndian.Uint16(post[rowsFlagsAt:])&statementEnd != 0 {
		s.statement(at, s.pending)
		s.pending = 0
	}
	return nil
}

func (s *scanner) statement(at time.Time, size int64) {
	if s.at.IsZero() {
		s.at, s.committed = at, at
	}
	s.visit(Statement{Bytes: size, At: s.at, Committed: s.committed})
}

// packed reads a compressed transaction: what it holds is what is applied.
func (s *scanner) packed(body io.Reader) error {
	in := bufio.NewReader(body)
	size, compression, err := payloadFields(in)
	if err != nil {
		return err
	}
	payload := &io.LimitedReader{R: in, N: size}
	var plain io.Reader = payload
	switch compression {
	case compressionNone:
	case compressionZstd:
		unpacked, err := zstd.NewReader(payload, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(maxWindow))
		if err != nil {
			return fmt.Errorf("unpack a transaction: %w", err)
		}
		defer unpacked.Close()
		plain = unpacked
	default:
		return fmt.Errorf("a transaction is packed in an unknown way (%d)", compression)
	}
	if err := s.events(plain, false); err != nil {
		return err
	}
	if payload.N > 0 {
		return errCut
	}
	return nil
}

// payloadFields reads the type, length and value triples ahead of a packed transaction.
func payloadFields(in *bufio.Reader) (size int64, compression uint64, err error) {
	size = -1
	for {
		kind, err := number(in)
		if err != nil {
			return 0, 0, errCut
		}
		if kind == payloadEnd {
			break
		}
		if _, err := number(in); err != nil {
			return 0, 0, errCut
		}
		value, err := number(in)
		if err != nil {
			return 0, 0, errCut
		}
		switch kind {
		case payloadSize:
			size = int64(value)
		case payloadCompression:
			compression = value
		}
	}
	if size < 0 {
		return 0, 0, errors.New("a packed transaction does not say its size")
	}
	return size, compression, nil
}

// number reads a MySQL length-encoded integer.
func number(in *bufio.Reader) (uint64, error) {
	first, err := in.ReadByte()
	if err != nil {
		return 0, err
	}
	width := map[byte]int{0xfc: 2, 0xfd: 3, 0xfe: 8}[first]
	if width == 0 {
		return uint64(first), nil
	}
	var raw [8]byte
	if _, err := io.ReadFull(in, raw[:width]); err != nil {
		return 0, err
	}
	return binary.LittleEndian.Uint64(raw[:]), nil
}
