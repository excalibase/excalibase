package auth

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"golang.org/x/crypto/argon2"

	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// Going back a release keeps every sign-in working: the former release computes
// whatever settings a hash names, up to its own (t=3, 64 MiB, p=4). This reads
// a hash written today the way it does (EXC-1419).
func TestAHashWrittenTodayIsReadableByTheFormerRelease(t *testing.T) {
	password := testutil.FixturePassword("rollback")
	encoded, err := HashPassword(context.Background(), password)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(encoded, "$")
	var memory, passes uint32
	var threads uint8
	if len(parts) != 6 || parts[1] != "argon2id" {
		t.Fatalf("format %q", encoded)
	}
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &memory, &passes, &threads); err != nil {
		t.Fatal(err)
	}
	salt, saltErr := base64.RawStdEncoding.DecodeString(parts[4])
	key, keyErr := base64.RawStdEncoding.DecodeString(parts[5])
	if saltErr != nil || keyErr != nil || memory > 64*1024 || passes > 3 || threads > 4 {
		t.Fatalf("the former release would refuse %q", parts[3])
	}
	if got := argon2.IDKey([]byte(password), salt, passes, memory, threads, uint32(len(key))); string(got) != string(key) {
		t.Fatal("the named settings do not give the stored key")
	}
}
