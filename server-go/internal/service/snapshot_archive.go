package service

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strings"
)

// A project database holds objects only the platform can create (EXC-1334):
// its event triggers, the realtime publication and the extensions the platform
// turns on. pg_dump has no option to leave them out, so their entries in the
// table of contents of the custom-format archive are emptied as it streams
// past: the number of entries is written before them, so they stay, with
// nothing to run. Memory holds one entry at a time and never a large one, and
// the data after the table of contents is copied as it is.

const (
	archiveMagic = "PGDMP"
	// The format pg_dump writes: 1.14 in Postgres 14 and 15, 1.15 in 16,
	// 1.16 in 17 and 18.
	archiveMajor  = 1
	archiveOldest = 14
	archiveNewest = 16
	// The most of one entry kept in memory. The platform's own are far
	// smaller, so a larger one is the customer's and is copied through.
	archiveHeld     = 64 << 10
	offsetPositions = 2 // a data position recorded in the file
)

var errArchive = errors.New("snapshot archive")

// platformEnabled are the extensions a load cannot create: the platform turns
// them on. platformCommented are the ones a customer turns on in Studio, which
// the platform's superuser then owns, so only the comment on them fails.
var (
	platformEnabled   = []string{"pg_stat_statements", "pgaudit", "pg_freespacemap"}
	platformCommented = append([]string{"vector", "postgis"}, platformEnabled...)
)

// span is one field, its length included, in the bytes held.
type span struct{ from, to int }

type tocEntry struct {
	desc, tag, owner, stmt     string
	defn, drop, copy, ownerSet span
}

// copyWithoutPlatformEntries copies src to dst, emptying the platform's entries
// when src is a custom-format archive. Nothing is written before the header is
// accepted; a failure after that leaves a cut file and returns an error.
func copyWithoutPlatformEntries(dst io.Writer, src io.Reader, publication string) error {
	in := bufio.NewReader(src)
	start, err := in.Peek(len(archiveMagic) + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if string(start) != archiveMagic+string(rune(archiveMajor)) {
		_, err := io.Copy(dst, in)
		return err
	}
	r := &archiveReader{in: in, out: bufio.NewWriter(dst), limit: math.MaxInt}
	r.header()
	entries := r.count()
	r.flush()
	r.limit = archiveHeld
	for i := 0; i < entries && r.err == nil; i++ {
		if entry := r.entry(); r.err == nil {
			r.write(entry, publication)
		}
	}
	if r.err != nil {
		return fmt.Errorf(wrappedPair, errArchive, r.err)
	}
	if err := r.out.Flush(); err != nil {
		return err
	}
	_, err = io.Copy(dst, in)
	return err
}

// isPlatformEntry names what only the platform made. A customer can name a
// publication like the platform's, so names are compared whole and the owner is
// asked too: no login a customer holds is the superuser. The extensions are
// ones only a superuser can create, and have no owner in the archive.
func isPlatformEntry(e tocEntry, publication string) bool {
	platformOwns := e.owner == defaultPostgresSuperuser
	switch e.desc {
	case "EVENT TRIGGER":
		return platformOwns && strings.HasPrefix(e.tag, "excalibase_")
	case "PUBLICATION":
		return platformOwns && e.tag == publication
	case "PUBLICATION TABLE", "PUBLICATION TABLES IN SCHEMA":
		return platformOwns && addsTo(e.stmt, publication)
	case "EXTENSION":
		return slices.Contains(platformEnabled, e.tag)
	case "COMMENT":
		name, ok := strings.CutPrefix(e.tag, "EXTENSION ")
		return ok && slices.Contains(platformCommented, name)
	}
	return false
}

// addsTo says whether statement adds to this publication. The tag holds its
// name and the table's with a space between, which a name may hold too, so the
// statement pg_dump wrote is read.
func addsTo(statement, publication string) bool {
	quoted := `"` + strings.ReplaceAll(publication, `"`, `""`) + `"`
	return strings.HasPrefix(statement, "ALTER PUBLICATION "+publication+" ADD ") ||
		strings.HasPrefix(statement, "ALTER PUBLICATION "+quoted+" ADD ")
}

// archiveReader reads pg_dump's integers and strings, holding the bytes read
// until they are written. The first failure sticks.
type archiveReader struct {
	in      *bufio.Reader
	out     *bufio.Writer
	held    []byte
	limit   int
	spilled bool // the start of this entry is already written
	err     error
	minor   byte
	intSize int
	offSize int
}

func (r *archiveReader) flush() {
	if r.err == nil {
		_, r.err = r.out.Write(r.held)
	}
	r.held = r.held[:0]
}

// bytes reads the next n bytes and holds them.
func (r *archiveReader) bytes(n int) []byte {
	if len(r.held)+n > r.limit {
		r.spilled = true
		r.flush()
	}
	from := len(r.held)
	r.held = slices.Grow(r.held, n)[:from+n]
	if r.err == nil {
		if _, err := io.ReadFull(r.in, r.held[from:]); err != nil {
			r.err = fmt.Errorf("ends early: %w", err)
		}
	}
	if r.err != nil {
		clear(r.held[from:])
	}
	return r.held[from:]
}

// through copies the next n bytes to the output without holding them.
func (r *archiveReader) through(n int) {
	r.spilled = true
	r.flush()
	if r.err != nil {
		return
	}
	if _, err := io.CopyN(r.out, r.in, int64(n)); err != nil {
		r.err = fmt.Errorf("ends early: %w", err)
	}
}

func (r *archiveReader) int() int {
	b := r.bytes(1 + r.intSize)
	value := 0
	for i := r.intSize; i > 0; i-- {
		value = value<<8 | int(b[i])
	}
	if b[0] != 0 {
		return -value
	}
	return value
}

// str reads a string; a negative length is pg_dump's NULL. A string too large
// to hold is copied through and reads as empty.
func (r *archiveReader) str() (string, bool) {
	n := r.int()
	switch {
	case n < 0:
		return "", false
	case n > r.limit:
		r.through(n)
		return "", true
	}
	return string(r.bytes(n)), true
}

// skip reads a string nothing looks at.
func (r *archiveReader) skip() bool {
	n := r.int()
	switch {
	case n < 0:
		return false
	case n > r.limit:
		r.through(n)
	default:
		r.bytes(n)
	}
	return true
}

// field reads a string and says where it is held.
func (r *archiveReader) field() (string, span) {
	from := len(r.held)
	s, _ := r.str()
	return s, span{from, len(r.held)}
}

func (r *archiveReader) header() {
	b := r.bytes(len(archiveMagic) + 6)
	r.minor, r.intSize, r.offSize = b[6], int(b[8]), int(b[9])
	if r.err == nil && (r.minor < archiveOldest || r.minor > archiveNewest) {
		r.err = fmt.Errorf("format 1.%d is not one this version reads", r.minor)
	}
	if r.err == nil && (r.intSize < 1 || r.intSize > 8) {
		r.err = fmt.Errorf("integers of %d bytes", r.intSize)
	}
	if r.minor >= 15 {
		r.bytes(1) // compression algorithm
	} else {
		r.int() // compression level
	}
	for range 7 { // creation time
		r.int()
	}
	for range 3 { // database, server version, pg_dump version
		r.skip()
	}
}

func (r *archiveReader) count() int {
	n := r.int()
	if n < 0 {
		r.err = errors.New("a negative entry count")
		return 0
	}
	return n
}

func (r *archiveReader) entry() tocEntry {
	r.held, r.spilled = r.held[:0], false
	var e tocEntry
	r.int()  // dump id
	r.int()  // has data
	r.skip() // catalog ids
	r.skip()
	e.tag, _ = r.str()
	e.desc, _ = r.str()
	r.int() // section
	e.stmt, e.defn = r.field()
	_, e.drop = r.field()
	_, e.copy = r.field()
	for range 3 { // namespace, tablespace, access method
		r.skip()
	}
	if r.minor >= 16 {
		r.int() // relation kind
	}
	e.owner, e.ownerSet = r.field()
	r.skip() // with oids
	r.dependencies()
	// A rewritten entry moves the data, so a recorded position would be wrong.
	// pg_dump records none when it writes into a pipe, as it does here.
	if state := r.bytes(1 + r.offSize)[0]; state == offsetPositions && r.err == nil {
		r.err = errors.New("records data positions")
	}
	return e
}

// dependencies skips an entry's list of them, which a NULL ends.
func (r *archiveReader) dependencies() {
	more := true
	for more && r.err == nil {
		more = r.skip()
	}
}

// write sends the entry on. The platform's own is left with nothing to run and
// no owner to set. The schema the platform installs extensions into may be
// there already: a new project has it once an extension is turned on
// (EXC-1083). pg_restore --no-owner writes its own CREATE SCHEMA unless the
// definition starts with a comment.
func (r *archiveReader) write(e tocEntry, publication string) {
	switch {
	case r.spilled:
	case isPlatformEntry(e, publication):
		// From the last to the first, so the earlier places stay true.
		for _, field := range []span{e.ownerSet, e.copy, e.drop, e.defn} {
			r.replace(field, "")
		}
	case e.desc == "SCHEMA" && e.tag == "extensions" && e.owner == defaultPostgresSuperuser:
		r.replace(e.defn, "-- the platform's schema for extensions\nCREATE SCHEMA IF NOT EXISTS extensions;\n")
	}
	r.flush()
}

// replace puts value where a string was held.
func (r *archiveReader) replace(field span, value string) {
	r.held = slices.Replace(r.held, field.from, field.to, append(r.number(len(value)), value...)...)
}

// number writes n as pg_dump does: a sign byte, then little-endian.
func (r *archiveReader) number(n int) []byte {
	var wide [8]byte
	binary.LittleEndian.PutUint64(wide[:], uint64(n))
	return append([]byte{0}, wide[:r.intSize]...)
}
