package platformsql

import (
	"strings"
	"testing"
)

func TestIsMarkedOnlyNearTheStartOfTheStatement(t *testing.T) {
	cases := map[string]bool{
		"SELECT " + Marker + " 1":       true,
		"\n\tSELECT\n" + Marker + "\n1": true,
		Marker + " SELECT 1":            true,
		"SELECT 1 " + Marker:            true,
		"SELECT 1":                      false,
		"/* other */ SELECT 1":          false,
		"":                              false,
		"SELECT " + strings.Repeat("x", 80) + Marker: false,
	}
	for statement, want := range cases {
		if got := IsMarked(statement); got != want {
			t.Errorf("IsMarked(%q) = %v, want %v", statement, got, want)
		}
	}
}
