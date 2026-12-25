package service

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"testing"
)

// minimalGzippedTar produces a one-entry tar.gz so tests have a real
// stream to push through CopyToContainer. The test fake just drains
// it; what matters is non-zero bytes through the pipeline.
func minimalGzippedTar(t *testing.T) []byte {
	t.Helper()
	var raw bytes.Buffer
	tw := tar.NewWriter(&raw)
	body := []byte("PG_VERSION\n16\n")
	hdr := &tar.Header{Name: "PG_VERSION", Mode: 0644, Size: int64(len(body))}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	hba := []byte("local all all peer\n")
	if err := tw.WriteHeader(&tar.Header{Name: "pg_hba.conf", Mode: 0600, Size: int64(len(hba))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(hba); err != nil {
		t.Fatal(err)
	}
	tw.Close()
	var gz bytes.Buffer
	gw := gzip.NewWriter(&gz)
	gw.Write(raw.Bytes())
	gw.Close()
	return gz.Bytes()
}
