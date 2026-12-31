package service

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/imagedigest"
)

// EXC-1468: a deploy holds its app while the registry is asked; the next deploy must still be waiting when it lets go.
func TestARegistryIsGivenUpOnBeforeTheNextDeployIs(t *testing.T) {
	if imagedigest.LongestAnswer >= defaultDeployLeaseWait {
		t.Fatalf("a registry may take %s, the next deploy waits %s", imagedigest.LongestAnswer, defaultDeployLeaseWait)
	}
}

// A deploy asks its registry at most three times under the app's lease (without a login, with one, and for the
// volumes). Somebody who deletes or pauses the app meanwhile must still be waiting when the last one ends.
func TestADeletionOutwaitsEveryLookupOfADeploy(t *testing.T) {
	if 3*imagedigest.LongestAnswer >= defaultLifecycleLeaseWait {
		t.Fatalf("a deploy may ask its registry for %s, a deletion waits %s", 3*imagedigest.LongestAnswer, defaultLifecycleLeaseWait)
	}
}
