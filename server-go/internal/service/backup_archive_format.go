package service

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
)

// maxArchiveMetadataSize bounds a backup.info or timeline history file.
const maxArchiveMetadataSize = 1 << 20

// barmanTimeLayout is how Barman writes end_time in backup.info.
const barmanTimeLayout = "2006-01-02 15:04:05.999999Z07:00"

// archivedBackup is what a base backup's backup.info says about where it lies.
type archivedBackup struct {
	timeline int
	endLSN   uint64
	endTime  time.Time
}

// parseBackupInfo reads a Barman backup.info. done is false for a backup that
// never completed, which says nothing else worth reading.
func parseBackupInfo(data []byte) (backup archivedBackup, done bool, err error) {
	fields := map[string]string{}
	lines := bufio.NewScanner(bytes.NewReader(data))
	lines.Buffer(nil, maxArchiveMetadataSize)
	for lines.Scan() {
		if key, value, ok := strings.Cut(lines.Text(), "="); ok {
			fields[key] = value
		}
	}
	if err := lines.Err(); err != nil {
		return archivedBackup{}, false, err
	}
	if fields["status"] != "DONE" {
		return archivedBackup{}, false, nil
	}
	if backup.timeline, err = strconv.Atoi(fields["timeline"]); err != nil {
		return archivedBackup{}, false, fmt.Errorf("timeline: %w", err)
	}
	if backup.endLSN, err = parseLSN(fields["end_xlog"]); err != nil {
		return archivedBackup{}, false, fmt.Errorf("end_xlog: %w", err)
	}
	if backup.endTime, err = time.Parse(barmanTimeLayout, fields["end_time"]); err != nil {
		return archivedBackup{}, false, fmt.Errorf("end_time: %w", err)
	}
	return backup, true, nil
}

// parseLSN reads a WAL position written as two hex halves, "0/79001390".
func parseLSN(text string) (uint64, error) {
	high, low, ok := strings.Cut(text, "/")
	if !ok {
		return 0, fmt.Errorf("not a WAL position: %q", text)
	}
	h, err := strconv.ParseUint(high, 16, 32)
	if err != nil {
		return 0, fmt.Errorf("not a WAL position: %q: %w", text, err)
	}
	l, err := strconv.ParseUint(low, 16, 32)
	if err != nil {
		return 0, fmt.Errorf("not a WAL position: %q: %w", text, err)
	}
	return h<<32 | l, nil
}

// parseTimelineHistory reads a Postgres timeline history file into the WAL
// position at which each ancestor was left.
func parseTimelineHistory(data []byte) (map[int]uint64, error) {
	left := map[int]uint64{}
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		if len(fields) < 2 {
			return nil, fmt.Errorf("unreadable history line %q", line)
		}
		timeline, err := strconv.Atoi(fields[0])
		if err != nil {
			return nil, fmt.Errorf("unreadable history line %q: %w", line, err)
		}
		if left[timeline], err = parseLSN(fields[1]); err != nil {
			return nil, err
		}
	}
	return left, nil
}

// readArchiveFile reads one small archive object, unpacking a gzipped one.
func readArchiveFile(body io.Reader, key string) ([]byte, error) {
	if strings.HasSuffix(key, ".gz") {
		unpacked, err := gzip.NewReader(body)
		if err != nil {
			return nil, fmt.Errorf("unpack %s: %w", key, err)
		}
		defer func() { _ = unpacked.Close() }()
		body = unpacked
	}
	data, err := io.ReadAll(io.LimitReader(body, maxArchiveMetadataSize))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", key, err)
	}
	return data, nil
}
