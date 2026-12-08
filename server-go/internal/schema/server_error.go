package schema

import (
	"errors"

	"github.com/go-sql-driver/mysql"
	"github.com/lib/pq"
)

// ServerReported says err is an error the database server itself answered with (a Postgres or MySQL error such as a
// lock timeout or a constraint violation). Such a statement was refused whole: nothing of it applied. Any other failure
// (a lost connection, a cancelled context, a read that timed out) leaves it unknown whether the statement landed.
func ServerReported(err error) bool {
	var postgres *pq.Error
	var mysqlErr *mysql.MySQLError
	return errors.As(err, &postgres) || errors.As(err, &mysqlErr)
}
