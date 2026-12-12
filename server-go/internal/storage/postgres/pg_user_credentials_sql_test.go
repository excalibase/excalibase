package postgres

import (
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// The undo's makers chain names a service account the way actorID does; a
// renamed prefix would leave what service accounts made out of the undo.
func TestTheMakersChainNamesServiceAccountsAsActorsDo(t *testing.T) {
	chain := "SELECT '" + domain.ServiceAccountActorPrefix + "' || k.service_account_id"
	for name, query := range map[string]string{
		"service account keys": revokeMadeServiceAccountKeys, "storage keys": dropMadeStorageKeysSQL,
		"deploy tokens": dropMadeDeployTokensSQL, "sdk keys": pendMadeSDKKeysSQL, "log drains": dropRecentLogDrainsSQL,
		"added members": addedMembersSQL, "listed changes": listAccessChangesSQL, "members' sdk keys": pendMemberSDKKeysSQL,
	} {
		if !strings.Contains(query, chain) {
			t.Errorf("the %s query does not follow keys made by service accounts", name)
		}
	}
}
