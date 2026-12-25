package service

import (
	"errors"
	"strings"
	"time"
)

// A command fed by stdin can end early and still report success (EXC-1283). So every batch ends
// with a row of our own, and an answer without it says nothing: nothing is decided on it.

const (
	mysqlEndRow = "excalibase-end\n"
	mysqlEndSQL = "SELECT 'excalibase-end';\n"
	// mysqlListsApart is the least time between the two lists that call a file lost.
	mysqlListsApart = 30 * time.Second
)

var errShortAnswer = errors.New("the server's answer arrived incomplete")

// wholeAnswer is out without its last row, and an error when that row is not all there.
func wholeAnswer(out string) (string, error) {
	rows, ok := strings.CutSuffix(out, mysqlEndRow)
	if !ok || (rows != "" && !strings.HasSuffix(rows, "\n")) {
		return "", errShortAnswer
	}
	return rows, nil
}

// missingTwice is whether an earlier pass's list had no file at key either.
func (a *MySQLBackupAdapter) missingTwice(key string) bool {
	now := a.now()
	first, seen := a.absent.LoadOrStore(key, now)
	at, ok := first.(time.Time)
	return seen && ok && now.Sub(at) >= mysqlListsApart
}
