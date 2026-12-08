package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/testutil/testca"
)

// A database that is not there yet and one that refuses the login are different answers: the first is asked again,
// the second is final.
func TestProbeUnavailable_ReadsTheMySQLDriversErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"invalid connection":    {mysql.ErrInvalidConn, true},
		"wrapped":               {fmt.Errorf("query: %w", mysql.ErrInvalidConn), true},
		"server shutdown 1053":  {&mysql.MySQLError{Number: 1053, Message: "Server shutdown in progress"}, true},
		"access denied 1045":    {&mysql.MySQLError{Number: 1045, Message: "Access denied"}, false},
		"unknown database 1049": {&mysql.MySQLError{Number: 1049, Message: "Unknown database"}, false},
	} {
		if got := probeUnavailable(tc.err); got != tc.want {
			t.Errorf("%s: probeUnavailable = %v, want %v", name, got, tc.want)
		}
	}
}

// droppingDatabase accepts a connection and closes it at once, counting each, as a server that is restarting does.
func droppingDatabase(t *testing.T) (host string, port int, attempts *atomic.Int32) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	attempts = new(atomic.Int32)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			attempts.Add(1)
			_ = conn.Close()
		}
	}()
	t.Cleanup(func() { _ = listener.Close() })
	return "127.0.0.1", listener.Addr().(*net.TCPAddr).Port, attempts
}

func TestVerifyRole_AMySQLDatabaseThatDropsTheConnectionIsUnavailable(t *testing.T) {
	host, port, _ := droppingDatabase(t)
	ca := testca.New(t, "mysql ca")
	verifier := &TenantRoleVerifier{overrides: dsnOverrides{host: host, port: strconv.Itoa(port)}, timeout: 5 * time.Second}
	inst := &domain.DatabaseInstance{ProjectID: "p", DBType: domain.MySQL, Host: "db.test"}

	err := verifier.VerifyRole(context.Background(), inst, "app", "pw", ca.PEM)
	if !errors.Is(err, ErrDatabaseUnavailable) {
		t.Fatalf("got %v, want ErrDatabaseUnavailable", err)
	}
	if strings.Contains(err.Error(), "pw") || strings.Contains(err.Error(), "EOF") || strings.Contains(err.Error(), "invalid connection") {
		t.Errorf("driver text reached the message: %v", err)
	}
}

// Through Probe itself: the cause must survive the wrapping or the retry never happens.
func TestProbe_AsksAgainOfADatabaseThatDropsTheConnectionAndKeepsTheCause(t *testing.T) {
	host, port, attempts := droppingDatabase(t)
	vault := newFakeVault()
	vault.data["projects/proj_a/credentials/excalibase_app"] = appRecord()
	probe := &VaultDatabaseProbe{
		vault: vault, overrides: dsnOverrides{host: host, port: strconv.Itoa(port), sslmode: "disable"},
		timeout: 2 * time.Second, settle: 400 * time.Millisecond, interval: 30 * time.Millisecond,
	}

	err := probe.Probe(context.Background(), "proj_a")
	if err == nil || !probeUnavailable(err) {
		t.Fatalf("the cause was lost: %v", err)
	}
	if attempts.Load() < 3 {
		t.Errorf("%d attempts, want the probe to ask again", attempts.Load())
	}
}

func TestProbe_AsksAgainOfAMySQLDatabaseThatDropsTheConnection(t *testing.T) {
	host, port, attempts := droppingDatabase(t)
	ca := testca.New(t, "mysql ca")
	vault := newFakeVault()
	vault.data["projects/proj_a/credentials/excalibase_app"] = map[string]string{
		"host": "db.test", "port": strconv.Itoa(port), "username": "app", "password": "pw",
		"database": "app", "engine": "mysql", domain.CredentialServerCAKey: ca.PEM,
	}
	probe := &VaultDatabaseProbe{
		vault: vault, overrides: dsnOverrides{host: host, port: strconv.Itoa(port)},
		timeout: 2 * time.Second, settle: 400 * time.Millisecond, interval: 30 * time.Millisecond,
	}
	err := probe.Probe(context.Background(), "proj_a")
	if err == nil || !probeUnavailable(err) || attempts.Load() < 3 {
		t.Fatalf("err %v after %d attempts", err, attempts.Load())
	}
}
