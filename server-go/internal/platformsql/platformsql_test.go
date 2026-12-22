package platformsql

import "testing"

func TestIsMarkedOnlyAtTheStartOfTheStatement(t *testing.T) {
	cases := map[string]bool{
		Marker + " SELECT 1":           true,
		"\n\t" + Marker + "\nSELECT 1": true,
		"SELECT 1 " + Marker:           false,
		"SELECT 1":                     false,
		"/* other */ SELECT 1":         false,
		"":                             false,
	}
	for statement, want := range cases {
		if got := IsMarked(statement); got != want {
			t.Errorf("IsMarked(%q) = %v, want %v", statement, got, want)
		}
	}
}
