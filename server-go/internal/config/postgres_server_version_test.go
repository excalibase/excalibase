package config

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

// EXC-1053: the oldest minor of each major that carries the November 2026
// security release.
var securityReleaseMinor = map[string]int{"14": 25, "15": 20, "16": 16, "17": 12}

func TestCatalogueNamesAServerVersionWithTheSecurityRelease(t *testing.T) {
	for _, entry := range PostgresCatalogEntries() {
		floor, known := securityReleaseMinor[entry.Major]
		if !known {
			t.Errorf("major %s has no security floor; add it here", entry.Major)
			continue
		}
		major, minor, _ := strings.Cut(entry.ServerVersion, ".")
		number, err := strconv.Atoi(minor)
		if major != entry.Major || err != nil || number < floor {
			t.Errorf("major %s: serverVersion %q, want %s.%d or newer", entry.Major, entry.ServerVersion, entry.Major, floor)
		}
	}
}

func TestParseRefusesAServerVersionOfAnotherShape(t *testing.T) {
	for _, bad := range []string{"16.16", "17", "17.x", "17.12 && true"} {
		_, err := parsePostgresCatalog([]byte("majors:\n  - major: \"17\"\n" +
			"    baseImage: ghcr.io/x/y@sha256:aa\n    serverVersion: \"" + bad + "\"\n"))
		if err == nil || !strings.Contains(err.Error(), "serverVersion") {
			t.Errorf("serverVersion %q: error %v, want a refusal naming serverVersion", bad, err)
		}
	}
}

func TestBuildMatrixCarriesTheServerVersion(t *testing.T) {
	raw, err := RenderBuildMatrix()
	if err != nil {
		t.Fatalf("RenderBuildMatrix: %v", err)
	}
	var rows []BuildMatrixEntry
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for i, entry := range PostgresCatalogEntries() {
		if rows[i].ServerVersion == "" || rows[i].ServerVersion != entry.ServerVersion {
			t.Errorf("major %s: matrix serverVersion %q, catalogue %q", entry.Major, rows[i].ServerVersion, entry.ServerVersion)
		}
	}
}
