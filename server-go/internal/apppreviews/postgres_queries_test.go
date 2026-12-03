package apppreviews

import (
	"strings"
	"testing"
)

// scannedColumns is what scanPreview reads, in its order; every select of a preview must list exactly these.
var scannedColumns = []string{"id", "app_id", "project_id", "number", "hostname", "status", "commit_sha", "COALESCE(deployed_sha, '')",
	"COALESCE(failure_reason, '')", "created_by", "created_at", "updated_at"}

func TestEveryPreviewSelectListsTheColumnsTheScannerReads(t *testing.T) {
	queries := map[string]string{
		"by number": selectPreviewByNumberSQL, "by id": selectPreviewByIDSQL, "of an app": selectAppPreviewsSQL,
		"of a project": selectProjectPreviewsSQL, "due": selectDuePreviewsSQL,
	}
	want := strings.Join(scannedColumns, ", ")
	for name, query := range queries {
		list, _, found := strings.Cut(strings.TrimPrefix(query, "SELECT "), " FROM ")
		if !strings.HasPrefix(query, "SELECT ") || !found {
			t.Errorf("%s: not a SELECT ... FROM statement", name)
			continue
		}
		if list != want {
			t.Errorf("%s: columns\n  %s\nwant what scanPreview reads\n  %s", name, list, want)
		}
	}
}
