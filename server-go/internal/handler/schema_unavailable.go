package handler

import (
	"database/sql/driver"
	"errors"
	"io"
	"net"
	"net/http"

	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"
)

// What a customer reads when the database's state, not their statement, is the trouble (EXC-1070). The
// database's own text can name addresses and files; it stays in the log.
const (
	errDatabaseUnreachable = "the database cannot be reached right now; try again in a moment, and check its status on the project page"
	// A change may have been applied before the connection went.
	errDatabaseConnectionLost = "the connection to the database was lost; if you were changing something, check whether the change was applied before repeating it"
	errDatabaseDiskFull       = "the database's disk is full"
	errDatabaseReported       = "the database reported an error; its logs on the project page say what it was"
)

// databaseUnable reports the sentence and status that stand in for the database's text; code is the
// status the caller would answer with.
func databaseUnable(err error, code int) (string, int, bool) {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		return postgresUnable(pqErr.Code, code)
	}
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) {
		return mysqlUnable(mysqlErr.Number)
	}
	var network *net.OpError
	if errors.As(err, &network) && network.Op == "dial" {
		return errDatabaseUnreachable, http.StatusServiceUnavailable, true
	}
	if network != nil || errors.Is(err, driver.ErrBadConn) || errors.Is(err, mysql.ErrInvalidConn) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errDatabaseConnectionLost, http.StatusServiceUnavailable, true
	}
	return "", 0, false
}

func postgresUnable(state pq.ErrorCode, code int) (string, int, bool) {
	switch state {
	case "57P01", "57P02":
		return errDatabaseConnectionLost, http.StatusServiceUnavailable, true
	case "57P03":
		return errDatabaseUnreachable, http.StatusServiceUnavailable, true
	case "53100":
		return errDatabaseDiskFull, http.StatusServiceUnavailable, true
	}
	// A customer's own dblink, missing library or RAISE ends in these classes too.
	switch state.Class() {
	case "08", "28", "58", "F0", "XX":
		return errDatabaseReported, code, true
	}
	return "", 0, false
}

func mysqlUnable(number uint16) (string, int, bool) {
	switch number {
	case 1021:
		return errDatabaseDiskFull, http.StatusServiceUnavailable, true
	case 1053:
		return errDatabaseUnreachable, http.StatusServiceUnavailable, true
	}
	return "", 0, false
}
