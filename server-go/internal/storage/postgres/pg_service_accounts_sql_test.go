package postgres

import (
	"strings"
	"testing"
)

// The queries spell their column lists out as one literal (no string joining); this pins each to the list its
// scanner reads, in order.
func TestServiceAccountQueriesSpellTheColumnsTheirScannersRead(t *testing.T) {
	keyColumns := "k." + strings.ReplaceAll(serviceAccountKeyColumns, ", ", ", k.")
	cases := []struct{ name, query, columns string }{
		{"listServiceAccountsSQL", listServiceAccountsSQL, serviceAccountColumns},
		{"listServiceAccountKeysSQL", listServiceAccountKeysSQL, keyColumns},
		{"findServiceAccountKeySQL", findServiceAccountKeySQL, keyColumns},
	}
	for _, tc := range cases {
		if !strings.HasPrefix(tc.query, "SELECT "+tc.columns) {
			t.Errorf("%s does not select %q first", tc.name, tc.columns)
		}
	}
}
