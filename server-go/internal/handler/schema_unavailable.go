package handler

import (
	"database/sql/driver"
	"errors"
	"io"
	"net"

	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"
)

// What a customer reads when their database is in no state to answer (EXC-1070). The database's own
// text names addresses and files; it stays in the log.
const (
	errDatabaseUnreachable = "the database cannot be reached right now; try again in a moment, and check its status on the project page"
	errDatabaseDiskFull    = "the database's disk is full"
)

// databaseUnable reports the sentence for an error that is about the database's state and not about
// the statement sent to it.
func databaseUnable(err error) (string, bool) {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		return postgresUnable(pqErr.Code)
	}
	var mysqlErr *mysql.MySQLError
	if errors.As(err, &mysqlErr) {
		return mysqlUnable(mysqlErr.Number)
	}
	var network *net.OpError
	if errors.As(err, &network) || errors.Is(err, driver.ErrBadConn) || errors.Is(err, mysql.ErrInvalidConn) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errDatabaseUnreachable, true
	}
	return "", false
}

func postgresUnable(code pq.ErrorCode) (string, bool) {
	switch code {
	case "53100":
		return errDatabaseDiskFull, true
	case "57014":
		// A statement that ran past its time limit is the caller's to change.
		return "", false
	}
	switch code.Class() {
	case "08", "28", "57", "58", "F0", "XX":
		return errDatabaseUnreachable, true
	}
	return "", false
}

func mysqlUnable(number uint16) (string, bool) {
	switch number {
	case 1021:
		return errDatabaseDiskFull, true
	case 1053:
		return errDatabaseUnreachable, true
	}
	return "", false
}
