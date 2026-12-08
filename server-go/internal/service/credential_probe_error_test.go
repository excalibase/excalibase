package service

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/lib/pq"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil"
)

// What the verifier calls "the database is not there to answer" is a restart, a refused or dropped connection, or a
// server that says it cannot take connections now. A wrong password and anything else stay what they were.
func TestClassifyProbeError(t *testing.T) {
	refused := &net.OpError{Op: "dial", Net: "tcp", Err: &os.SyscallError{Syscall: "connect", Err: syscall.ECONNREFUSED}}
	secret := testutil.FixturePassword("classify")
	for name, tc := range map[string]struct {
		err         error
		unavailable bool
	}{
		"server cannot connect now": {&pq.Error{Code: "57P03", Message: "the database system is starting up"}, true},
		"admin shutdown":            {&pq.Error{Code: "57P01", Message: "terminating connection due to administrator command"}, true},
		"connection refused":        {refused, true},
		"dropped":                   {io.ErrUnexpectedEOF, true},
		"wrong password":            {&pq.Error{Code: "28P01", Message: "password authentication failed for user " + secret}, false},
		"anything else":             {errors.New("syntax error"), false},
	} {
		t.Run(name, func(t *testing.T) {
			got := classifyProbeError(roleApp, tc.err)
			if errors.Is(got, ErrDatabaseUnavailable) != tc.unavailable {
				t.Errorf("unavailable = %v, want %v: %v", !tc.unavailable, tc.unavailable, got)
			}
			if !strings.Contains(got.Error(), roleApp) || strings.Contains(got.Error(), secret) {
				t.Errorf("the error must name the role and not the password: %v", got)
			}
		})
	}
}

func TestTenantRoleVerifierSaysUnavailableWhenNothingListens(t *testing.T) {
	t.Setenv("SCHEMA_DB_HOST", "127.0.0.1")
	t.Setenv("SCHEMA_DB_PORT", "1")
	t.Setenv("SCHEMA_DB_SSLMODE", "disable")
	v := NewTenantRoleVerifier()
	v.timeout = 2 * time.Second
	port := 5432
	inst := &domain.DatabaseInstance{ProjectID: rotProject, Host: "h.local", Port: &port, DatabaseName: "app", SSLMode: "require"}
	if err := v.VerifyRole(context.Background(), inst, roleApp, testutil.FixturePassword("verifier"), ""); !errors.Is(err, ErrDatabaseUnavailable) {
		t.Errorf("a refused connection is not reported as unavailable: %v", err)
	}
}
