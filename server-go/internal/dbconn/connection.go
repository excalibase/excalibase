// Package dbconn words a failure of a customer's database that is not their statement's (EXC-1070).
// A driver's or server's text can name addresses and files, so the customer reads a sentence and the
// error goes to the log.
package dbconn

import (
	"database/sql/driver"
	"errors"
	"io"
	"net"
	"net/http"

	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"
)

const (
	// NotRun is a connection that was never made: nothing was sent.
	NotRun = "the database cannot be reached right now, so nothing was run; try again in a moment, and check its status on the project page"
	// Unreachable is a database that says it is starting up or shutting down.
	Unreachable = "the database cannot be reached right now; try again in a moment, and check its status on the project page"
	// Lost is a connection that broke: a change may have been applied before it went.
	Lost     = "the connection to the database was lost; if you were changing something, check whether the change was applied before repeating it"
	DiskFull = "the database's disk is full"
	Reported = "the database reported an error; its logs on the project page say what it was"
)

// Unable is the sentence and status that stand in for the database's text on a screen that does not
// run the customer's own SQL; code is the status the caller would answer with.
func Unable(err error, code int) (string, int, bool) {
	if text, ok := Connection(err); ok {
		return text, http.StatusServiceUnavailable, true
	}
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		return postgresUnable(pqErr.Code, code)
	}
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) && mysqlErr.Number == 1021 {
		return DiskFull, http.StatusServiceUnavailable, true
	}
	return "", 0, false
}

func postgresUnable(state pq.ErrorCode, code int) (string, int, bool) {
	if state == "53100" {
		return DiskFull, http.StatusServiceUnavailable, true
	}
	// A customer's own dblink, missing library or RAISE ends in these classes too.
	switch state.Class() {
	case "08", "28", "58", "F0", "XX":
		return Reported, code, true
	}
	return "", 0, false
}

// Connection is the sentence for a connection that failed or was cut, and false for any other error.
// It is all the SQL runner replaces: there the database's words about a statement are the answer.
func Connection(err error) (string, bool) {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		switch pqErr.Code {
		case "57P01", "57P02":
			return Lost, true
		case "57P03":
			return Unreachable, true
		}
		return "", false
	}
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) {
		if mysqlErr.Number == 1053 {
			return Unreachable, true
		}
		return "", false
	}
	var network *net.OpError
	var dns *net.DNSError
	switch {
	case errors.As(err, &network) && network.Op == "dial", errors.As(err, &dns):
		return NotRun, true
	case network != nil, errors.Is(err, driver.ErrBadConn), errors.Is(err, mysql.ErrInvalidConn),
		errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return Lost, true
	}
	return "", false
}
