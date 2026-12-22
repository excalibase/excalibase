package schema

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/go-sql-driver/mysql"
)

func TestMySQLError_HidesTheClientAddress(t *testing.T) {
	cases := []struct {
		name    string
		number  uint16
		message string
		want    string
	}{
		{"1045 pod ip", 1045, "Access denied for user 'admin'@'10.42.7.19' (using password: YES)", "Access denied for user 'admin'@'%' (using password: YES)"},
		{"1045 ipv6", 1045, "Access denied for user 'admin'@'fd00:10:42::7' (using password: YES)", "Access denied for user 'admin'@'%' (using password: YES)"},
		{"1045 hostname", 1045, "Access denied for user 'admin'@'pod-7.cluster.local' (using password: NO)", "Access denied for user 'admin'@'%' (using password: NO)"},
		{"1044", 1044, "Access denied for user 'app'@'10.42.7.19' to database 'mysql'", "Access denied for user 'app'@'%' to database 'mysql'"},
		{"1142", 1142, "DROP command denied to user 'app'@'10.42.7.19' for table 'app.orders'", "DROP command denied to user 'app'@'%' for table 'app.orders'"},
		{"1143", 1143, "SELECT command denied to user 'app'@'10.42.7.19' for column 'c' in table 't'", "SELECT command denied to user 'app'@'%' for column 'c' in table 't'"},
		{"1370", 1370, "EXECUTE command denied to user 'app'@'10.42.7.19' for routine 'app.p'", "EXECUTE command denied to user 'app'@'%' for routine 'app.p'"},
		{"1698", 1698, "Access denied for user 'root'@'10.42.7.19'", "Access denied for user 'root'@'%'"},
		{"3118", 3118, "Access denied for user 'app'@'10.42.7.19'. Account is locked.", "Access denied for user 'app'@'%'. Account is locked."},
		{"1130 bare host", 1130, "Host '10.42.7.19' is not allowed to connect to this MySQL server", "Host '%' is not allowed to connect to this MySQL server"},
		{"1129 bare host", 1129, "Host '10.42.7.19' is blocked because of many connection errors; unblock with 'mysqladmin flush-hosts'", "Host '%' is blocked because of many connection errors; unblock with 'mysqladmin flush-hosts'"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := mysqlMessage(&mysql.MySQLError{Number: c.number, Message: c.message})
			want := fmt.Sprintf("%s (MySQL error %d)", c.want, c.number)
			if got != want {
				t.Fatalf("got  %q\nwant %q", got, want)
			}
		})
	}
}

func TestMySQLError_HidesTheAddressInAWrappedError(t *testing.T) {
	err := fmt.Errorf("open: %w", &mysql.MySQLError{Number: 1045, Message: "Access denied for user 'admin'@'10.42.7.19' (using password: YES)"})
	if got := mysqlMessage(err); strings.Contains(got, "10.42") {
		t.Fatalf("address leaked: %q", got)
	}
}

func TestMySQLError_KeepsTheCustomersOwnHost(t *testing.T) {
	// A definer or account the customer names in their own statement is theirs, not ours.
	for _, c := range []struct {
		number  uint16
		message string
	}{
		{1449, "The user specified as a definer ('report'@'10.0.0.5') does not exist"},
		{1396, "Operation CREATE USER failed for 'bob'@'10.0.0.5'"},
		{1062, "Duplicate entry 'a'@'b' for key 'PRIMARY'"},
		{1227, "Access denied; you need (at least one of) the SUPER privilege(s) for this operation"},
	} {
		got := mysqlMessage(&mysql.MySQLError{Number: c.number, Message: c.message})
		if !strings.HasPrefix(got, c.message) {
			t.Errorf("error %d changed: %q", c.number, got)
		}
	}
}

func TestMySQLError_OtherFailuresAreUntouched(t *testing.T) {
	if got := mysqlMessage(errors.New("dial tcp: boom")); got != "dial tcp: boom" {
		t.Fatalf("got %q", got)
	}
}
