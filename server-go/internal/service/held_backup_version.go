package service

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/storage"
)

// A kept backup's record does not say which Postgres its database ran. The file does: pg_dump writes the server's
// version into the head of a custom-format archive, within the first few hundred bytes.

// heldHeadBytes is how much of the object is read for it.
const heldHeadBytes = 4096

// heldHeadTimeout bounds that read: the customer waits for it, and a store that takes the connection and says nothing
// would hold the answer for storeSilenceLimit.
const heldHeadTimeout = 20 * time.Second

var (
	// ErrHeldBackupUnreadable is a stored backup that could not be opened just now: nothing was created.
	ErrHeldBackupUnreadable = errors.New("the stored backup cannot be read right now and nothing was changed; try again in a few minutes")
	// ErrHeldBackupNewer is a backup of a Postgres newer than every one offered: an older server may not load it.
	ErrHeldBackupNewer = errors.New("this held backup comes from a newer Postgres version than this platform offers, so it cannot be restored; download it instead")
)

// postgresMajorFor is the major the new database gets: the old one's, or where that is no longer offered the next newer
// one. A file that does not say gets the newest. Empty for MySQL, which has a default of its own.
func (r *HeldBackupRestorer) postgresMajorFor(ctx context.Context, backup storage.RetainedServiceBackup, format heldFormat) (string, error) {
	if heldEngineOf(format) != domain.PostgreSQL {
		return "", nil
	}
	head, err := r.readHead(ctx, backup)
	if err != nil {
		log.Printf("read the head of held backup %s: %v", backup.ID, err)
		return "", ErrHeldBackupUnreadable
	}
	old, told := heldServerMajor(head)
	if !told {
		log.Printf("held backup %s does not say its Postgres version; the newest is used", backup.ID)
	}
	return restoreMajor(old, offeredMajors())
}

func (r *HeldBackupRestorer) readHead(ctx context.Context, backup storage.RetainedServiceBackup) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, r.headLimit)
	defer cancel()
	bucket, key, err := r.objectOf(backup)
	if err != nil {
		return nil, err
	}
	creds, _ := r.storage.BackupStorage()
	store, err := r.open(ctx, creds)
	if err != nil {
		return nil, fmt.Errorf(openStoreFormat, err)
	}
	object, err := store.Get(ctx, bucket, key, fmt.Sprintf("bytes=0-%d", heldHeadBytes-1))
	if err != nil {
		return nil, err
	}
	defer object.Body.Close()
	return io.ReadAll(io.LimitReader(object.Body, heldHeadBytes))
}

// offeredMajors are the majors a database can be made with today.
func offeredMajors() []int {
	var majors []int
	for _, entry := range config.PostgresCatalogEntries() {
		if major, err := strconv.Atoi(entry.Major); err == nil && entry.Image != "" {
			majors = append(majors, major)
		}
	}
	return majors
}

// restoreMajor is the lowest offered major that is not older than old, and the newest for an unknown one (0): a dump
// loads into its own or a newer major, never surely into an older one.
func restoreMajor(old int, offered []int) (string, error) {
	best := 0
	for _, major := range offered {
		switch {
		case old == 0:
			best = max(best, major)
		case major >= old && (best == 0 || major < best):
			best = major
		}
	}
	if best == 0 {
		return "", ErrHeldBackupNewer
	}
	return strconv.Itoa(best), nil
}

// heldServerMajor reads the server's major from the head of a pg_dump custom-format archive (1.14 is Postgres 14 and 15,
// 1.15 is 16, 1.16 is 17). Anything it does not know says nothing, never a guess.
func heldServerMajor(head []byte) (int, bool) {
	r := bytes.NewReader(head)
	fixed := make([]byte, 11) // PGDMP, version (3), size of an integer, size of an offset, format
	if _, err := io.ReadFull(r, fixed); err != nil || string(fixed[:5]) != "PGDMP" || fixed[5] != 1 || fixed[6] < 12 || fixed[8] != 4 || fixed[10] != 1 {
		return 0, false
	}
	compression := 5 // a signed integer
	if fixed[6] >= 15 {
		compression = 1 // one byte
	}
	const date = 7 * 5 // seven signed integers
	if _, err := r.Seek(int64(compression+date), io.SeekCurrent); err != nil {
		return 0, false
	}
	if _, ok := dumpHeadText(r); !ok { // the database's name
		return 0, false
	}
	server, tool := dumpHeadMajor(r), dumpHeadMajor(r)
	// The backup is taken with the server's own pg_dump, so the two agree unless the head is damaged or foreign.
	if server == 0 || server != tool {
		return 0, false
	}
	return server, true
}

// dumpHeadMajor is the major of a version such as "14.25 (Debian ...)", or 0 for anything that is not one.
func dumpHeadMajor(r *bytes.Reader) int {
	version, ok := dumpHeadText(r)
	if !ok {
		return 0
	}
	major, err := strconv.Atoi(version[:len(version)-len(strings.TrimLeft(version, "0123456789"))])
	if err != nil || major > 99 {
		return 0
	}
	return major
}

// dumpHeadText is a string of the archive: a sign byte, four bytes of length, the bytes.
func dumpHeadText(r *bytes.Reader) (string, bool) {
	prefix := make([]byte, 5)
	if _, err := io.ReadFull(r, prefix); err != nil || prefix[0] != 0 {
		return "", false
	}
	length := binary.LittleEndian.Uint32(prefix[1:])
	if int64(length) > int64(r.Len()) {
		return "", false
	}
	text := make([]byte, length)
	_, err := io.ReadFull(r, text)
	return string(text), err == nil
}
