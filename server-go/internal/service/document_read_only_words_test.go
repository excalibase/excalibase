package service

import (
	"regexp"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/docbrowser"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// Every text about a full document database says the same: deletes and drops work, adding is refused, and
// dropping gives room back (EXC-1225). Studio's banner is held to it by ProjectDiskBanner.test.tsx.
func TestTheDocumentDatabaseTextsAgree(t *testing.T) {
	free := &domain.DatabaseInstance{Tier: domain.Free, DocumentDB: true}
	works := regexp.MustCompile(`(?i)delet\w*( documents)? and drop`)
	refused := regexp.MustCompile(`(?i)adding and changing data is refused`)
	for where, said := range map[string]string{
		"the alert":            documentReadOnlyMessage,
		"the mail":             documentReadOnlyAdvice,
		"the Documents page":   docbrowser.ErrDiskFull.Error(),
		"the 80% and 90% mail": diskMessage(free, 80),
		"the own-data warning": dataDiskMessage(free, 90),
	} {
		if !works.MatchString(said) || !refused.MatchString(said) {
			t.Errorf("%s: %s", where, said)
		}
		for _, wrong := range []string{"read but not write", "writing is refused", "reading still works", "does not free"} {
			if strings.Contains(strings.ToLower(said), wrong) {
				t.Errorf("%s says %q: %s", where, wrong, said)
			}
		}
	}
	givesRoom := regexp.MustCompile(`(?i)drop[^.]*(space|room)`)
	for where, said := range map[string]string{
		"the mail":               documentReadOnlyAdvice,
		"the Documents page":     docbrowser.ErrDiskFull.Error(),
		"the 80% and 90% advice": diskWarningAdvice(free),
	} {
		if !givesRoom.MatchString(said) {
			t.Errorf("%s does not say dropping gives room back: %s", where, said)
		}
	}
	if !strings.Contains(documentSecondOpening, "dropping collections and a bigger disk always work") {
		t.Errorf("over the plan's size, no way out that always works: %s", documentSecondOpening)
	}
}

// A Postgres or MySQL database takes no deletes through a document client: its words stay as they were.
func TestTheSQLDatabaseWarningsAreUnchanged(t *testing.T) {
	free := &domain.DatabaseInstance{Tier: domain.Free}
	if said := diskMessage(free, 80); !strings.Contains(said, "your app can read but not write") {
		t.Errorf("Postgres: %s", said)
	}
	if said := dataDiskMessage(free, 90); !strings.HasSuffix(said, "At 100% it becomes read-only: reading still works") {
		t.Errorf("Postgres: %s", said)
	}
}
