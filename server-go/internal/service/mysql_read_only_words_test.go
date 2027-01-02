package service

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1260: a held MySQL database takes DELETE and DROP as they are; the Postgres statements would
// only puzzle its owner.
func TestReadOnlyNotice_AMySQLOwnerIsToldWhatStillWorks(t *testing.T) {
	for tier, wayOut := range map[domain.TierType]string{domain.Free: "write to support for a larger disk", domain.Standard: "make the disk larger"} {
		lab := newDiskLab(t, "owner@example.test")
		lab.inst.DBType, lab.inst.Tier = domain.MySQL, tier
		if err := lab.instances.Update(lab.inst); err != nil {
			t.Fatal(err)
		}
		lab.readOnly(true, false)
		if len(lab.sender.sent) != 1 {
			t.Fatalf("%s: sent %d", tier, len(lab.sender.sent))
		}
		body := lab.sender.sent[0].TextBody
		for _, want := range []string{"Drop or empty (TRUNCATE TABLE)", "no disk space back", "OPTIMIZE TABLE cannot be run",
			"Dropping and emptying are both refused for a table that other tables refer to", "A very large DELETE first needs more disk", wayOut} {
			if !strings.Contains(body, want) {
				t.Errorf("%s: the mail lacks %q:\n%s", tier, want, body)
			}
		}
		if strings.Contains(body, "READ WRITE") || strings.Contains(body, "VACUUM") {
			t.Errorf("%s: Postgres advice to a MySQL owner:\n%s", tier, body)
		}
	}
}
