package accountdelete

import (
	"strings"
	"testing"
)

// The list and the write each spell their condition out. They must stay the same one, or an account is listed and
// never handled, or handled though it was not listed.
func TestTheListAndTheWriteShareOneCondition(t *testing.T) {
	condition := func(query, before, after string) string {
		_, rest, found := strings.Cut(query, before)
		if !found {
			t.Fatalf("no %q in %s", before, query)
		}
		return strings.TrimSuffix(rest, after)
	}
	const from, order = "FROM account_deletions WHERE ", " ORDER BY user_id"
	if list, write := condition(pastHoldSQL, from, order), condition(endHoldSQL, "WHERE user_id = $2 AND ", ""); list != write {
		t.Errorf("held deletions are listed by\n%s\nand ended by\n%s", list, write)
	}
	if list, write := condition(owedLinksSQL, from, order), condition(recordOwedLinkSQL, "WHERE user_id = $1 AND ", ""); list != write {
		t.Errorf("owed links are listed by\n%s\nand recorded by\n%s", list, write)
	}
}
