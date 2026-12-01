package postgres

import (
	"context"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// The key_id/secret_hash pairing is enforced here, not by a constraint, so the
// previous release can still run against the schema (EXC-763, migration 000138).
func TestCreateToken_RefusesHalfAnAccessKey(t *testing.T) {
	cases := map[string]*domain.AccessToken{
		"key id without a secret hash": {TokenHash: "EXCKA", KeyID: "EXCKA"},
		"secret hash without a key id": {TokenHash: "h", SecretHash: "digest"},
	}
	for name, token := range cases {
		if err := (&Store{}).CreateToken(context.Background(), token); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
