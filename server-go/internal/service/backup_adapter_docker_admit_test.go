package service

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"testing"
	"time"
)

func backupTarOf(t *testing.T, files map[string]string) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for name, body := range files {
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(body)), Uid: 999, Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf
}

// EXC-1293: the rebuilt database starts with the network shut, whatever its backup's pg_hba held.
func TestTheBackupOfARebuildIsExtractedShut(t *testing.T) {
	held := "host all all all reject # excalibase-restore\nlocal all all peer\nhost all all all scram-sha-256\n"
	source := backupTarOf(t, map[string]string{"PG_VERSION": "17\n", "pg_hba.conf": held})

	out := shutBackup(source)
	defer out.Close()
	got := map[string]string{}
	r := tar.NewReader(out)
	for {
		header, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		if header.Name != "excalibase.shut" && (header.Uid != 999 || header.Mode != 0o600) {
			t.Errorf("%s: owner or mode changed: %d %o", header.Name, header.Uid, header.Mode)
		}
		got[header.Name] = string(body)
	}
	want := "host all all 0.0.0.0/0 reject # excalibase-restore-unmatched\n" +
		"host all all ::/0 reject # excalibase-restore-unmatched\nlocal all all peer\nhost all all all scram-sha-256\n"
	if _, marked := got["excalibase.shut"]; !marked {
		t.Error("no marker: a DocumentDB database would start open")
	}
	if got["pg_hba.conf"] != want || got["PG_VERSION"] != "17\n" {
		t.Errorf("extracted:\n%q\n%q", got["pg_hba.conf"], got["PG_VERSION"])
	}
}

func TestABackupWithoutPgHBAIsNotExtractedOpen(t *testing.T) {
	out := shutBackup(backupTarOf(t, map[string]string{"PG_VERSION": "17\n"}))
	defer out.Close()
	if _, err := io.ReadAll(out); !errors.Is(err, errBackupHasNoHBA) {
		t.Errorf("err %v", err)
	}
}

// heldRead is a backup whose read is under way until it is let go.
type heldRead struct{ reading, letGo chan struct{} }

func (h heldRead) Read([]byte) (int, error) {
	close(h.reading)
	<-h.letGo
	return 0, io.EOF
}

// An extraction that ends early closes the backup right after, so nothing may still be reading it by then.
func TestAnEndedExtractionNoLongerReadsTheBackup(t *testing.T) {
	backup := heldRead{reading: make(chan struct{}), letGo: make(chan struct{})}
	out := shutBackup(backup)
	<-backup.reading
	closed := make(chan struct{})
	go func() { out.Close(); close(closed) }()
	select {
	case <-closed:
		t.Error("closed while the backup was still being read")
	case <-time.After(50 * time.Millisecond):
	}
	close(backup.letGo)
	<-closed
}
