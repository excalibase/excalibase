package mcpserver

import (
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// The stored reason no longer carries the cluster's words (EXC-1386); the agent's hint still has to be found.
func TestTheStoredReasonOfAClusterWithoutNetworkPoliciesIsRecognised(t *testing.T) {
	if !ciliumMissing(domain.MsgNoNetworkPolicies) {
		t.Fatal("the stored sentence is not recognised")
	}
}
