package docperm

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// engineCases is the contract shared with the engine's own PermissionTranslator:
// every case says whether the engine accepts the permission when it builds a
// project's rules. Each case was replayed against the engine's PermissionTranslator,
// RowSecurity, ColumnSecurity and WriteSecurity when it was written; replay them
// again when the engine's rules change.
type engineCases struct {
	Database    string          `json:"database"`
	Collections json.RawMessage `json:"collections"`
	Cases       []engineCase    `json:"cases"`
}

type engineCase struct {
	Name        string          `json:"name"`
	Collections json.RawMessage `json:"collections"`
	Table       string          `json:"table"`
	Operation   string          `json:"operation"`
	Permission  json.RawMessage `json:"permission"`
	Valid       bool            `json:"valid"`
	Reason      string          `json:"reason"`
}

func loadEngineCases(t *testing.T) engineCases {
	t.Helper()
	raw, err := os.ReadFile("testdata/engine_cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases engineCases
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	return cases
}

func TestThePlatformAgreesWithTheEngineOnEveryFixture(t *testing.T) {
	cases := loadEngineCases(t)
	for _, tc := range cases.Cases {
		t.Run(tc.Name, func(t *testing.T) { checkAgainstEngine(t, cases, tc) })
	}
}

func checkAgainstEngine(t *testing.T, all engineCases, tc engineCase) {
	t.Helper()
	declared := all.Collections
	if tc.Collections != nil {
		declared = tc.Collections
	}
	catalog, err := ParseCatalog(all.Database, string(declared))
	if err != nil {
		t.Fatal(err)
	}
	err = catalog.Check(tc.Table, "user", tc.Operation, tc.Permission)
	switch {
	case tc.Valid && err != nil:
		t.Fatalf("the engine accepts this, the platform refused: %v", err)
	case !tc.Valid && err == nil:
		t.Fatal("the engine refuses this, the platform accepted it")
	case !tc.Valid && !strings.Contains(err.Error(), tc.Reason):
		t.Errorf("reason %q does not mention %q", err.Error(), tc.Reason)
	}
}
