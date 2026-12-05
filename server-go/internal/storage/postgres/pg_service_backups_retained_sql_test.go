package postgres

import (
	"github.com/excalibase/provisioning-poc/internal/storage"
	"regexp"
	"strings"
	"testing"
)

// The move statement is one literal (Sonar flags SQL joined from parts), so the two column lists it
// carries are pinned here: each retained column takes exactly one value, in the same order.
func TestTheMoveStatementFillsEveryRetainedColumnOnce(t *testing.T) {
	insert := regexp.MustCompile(`INSERT INTO retained_service_backups \(([^)]*)\)`).FindStringSubmatch(moveServiceBackupsSQL)
	selected := regexp.MustCompile(`(?s)SELECT (.*?)\s+FROM moved`).FindStringSubmatch(moveServiceBackupsSQL)
	if insert == nil || selected == nil {
		t.Fatal("the statement no longer has an insert column list and a select list")
	}
	columns, values := splitList(insert[1]), splitList(selected[1])
	if len(columns) != len(values) {
		t.Fatalf("%d columns, %d values", len(columns), len(values))
	}
	for i, column := range columns {
		if !strings.HasSuffix(values[i], column) && column != "container_name" && column != "deleted_at" && column != "retained_until" {
			t.Errorf("column %s is filled from %s", column, values[i])
		}
	}
}

func splitList(list string) []string {
	var parts []string
	depth, start := 0, 0
	for i, r := range list {
		switch r {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				parts = append(parts, strings.TrimSpace(list[start:i]))
				start = i + 1
			}
		}
	}
	return append(parts, strings.TrimSpace(list[start:]))
}

func TestTheDeleteChoiceDecidesHowLongABackupIsRetained(t *testing.T) {
	if retainSeconds(storage.KeepBackups) <= 0 {
		t.Fatal("keeping retains for a period")
	}
	if got := retainSeconds(storage.DeleteBackups); got != 0 {
		t.Fatalf("deleting leaves the record due at once, got %v seconds", got)
	}
}

// Both reads name the same columns as the purge's, in the order scanRetainedBackup reads them, and
// both filter by org and by an unexpired retention.
func TestTheHeldBackupReadsShareTheColumnListAndFilterByOrg(t *testing.T) {
	columns := regexp.MustCompile(`(?s)SELECT (.*?)\s+FROM`)
	list, get := columns.FindStringSubmatch(listRetainedBackupsSQL), columns.FindStringSubmatch(getRetainedBackupSQL)
	if list == nil || get == nil || list[1] != get[1] {
		t.Fatalf("the two reads must select the same columns: %v vs %v", list, get)
	}
	if got := len(splitList(list[1])); got != 15 {
		t.Errorf("%d columns, scanRetainedBackup reads 15", got)
	}
	for name, query := range map[string]string{"list": listRetainedBackupsSQL, "get": getRetainedBackupSQL} {
		if !strings.Contains(query, "org_id = $1") || !strings.Contains(query, "retained_until > now()") {
			t.Errorf("%s must filter by org_id and an unexpired retention", name)
		}
	}
}

func TestTheHeldBackupListIsCappedAndTheGetIsNot(t *testing.T) {
	if !strings.Contains(listRetainedBackupsSQL, "ORDER BY deleted_at DESC, id LIMIT 500") {
		t.Error("the list must be ordered and capped at 500")
	}
	if strings.Contains(getRetainedBackupSQL, "LIMIT") {
		t.Error("the single read needs no cap")
	}
}
