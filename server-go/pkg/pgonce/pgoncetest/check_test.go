package pgoncetest_test

import (
	"database/sql"
	"fmt"
	"net"
	"testing"

	"github.com/excalibase/provisioning-poc/pkg/pgonce"
	"github.com/excalibase/provisioning-poc/pkg/pgonce/pgoncetest"
)

// recorder keeps what Check reports instead of failing, so that a test can hear it say no.
type recorder struct {
	testing.TB
	reports []string
}

func (r *recorder) Errorf(format string, args ...any) {
	r.reports = append(r.reports, fmt.Sprintf(format, args...))
}

func sendingOnce(reads pgonce.Reads) func(dsn string) (*sql.DB, error) {
	return func(dsn string) (*sql.DB, error) {
		connector, err := pgonce.NewConnector(dsn, &net.Dialer{}, reads)
		if err != nil {
			return nil, err
		}
		return sql.OpenDB(connector), nil
	}
}

// lib/pq as it comes lets database/sql send a statement again.
func asItComes(dsn string) (*sql.DB, error) { return sql.Open("postgres", dsn) }

// Five ways, each on a new and on a kept connection, each for a write and for a read.
func TestCheckSaysWhatEachPoolDoesWithALostAnswer(t *testing.T) {
	for _, c := range []struct {
		name       string
		readsAgain bool
		open       func(dsn string) (*sql.DB, error)
		reports    int
	}{
		{"writes once and reads once", false, sendingOnce(pgonce.ReadsOnce), 0},
		{"writes once and reads again", true, sendingOnce(pgonce.ReadsAgain), 0},
		// The 6 reads that have an answer to give: Query, QueryValues and Prepared.
		{"a read is not repeated though it should be", true, sendingOnce(pgonce.ReadsOnce), 6},
		{"a read is repeated though it should not be", false, sendingOnce(pgonce.ReadsAgain), 6},
		// All 10 writes, and the 4 reads sent with Exec.
		{"everything is sent again, reads allowed", true, asItComes, 14},
		{"everything is sent again, nothing allowed", false, asItComes, 20},
	} {
		t.Run(c.name, func(t *testing.T) {
			heard := &recorder{TB: t}
			pgoncetest.Check(heard, pgoncetest.DSN("disable"), c.readsAgain, c.open)
			if len(heard.reports) != c.reports {
				t.Errorf("%d reports, want %d: %q", len(heard.reports), c.reports, heard.reports)
			}
		})
	}
}
