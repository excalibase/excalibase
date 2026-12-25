package k8s

import "strconv"

// mysqlStatementBudgetPrefix starts the init_connect that limits a login's SELECTs; 0x6D6F636F2D is "moco-".
// It has no quote and no space, so it reads the same in my.cnf, on a command line and inside an SQL string.
const mysqlStatementBudgetPrefix = "SET@@SESSION.max_execution_time=IF(LEFT(CURRENT_USER(),5)=0x6D6F636F2D,0,"

// MySQLStatementBudget is the init_connect that gives a login the plan's statement limit of ms (EXC-1260).
// The limit is not a server setting: that also cuts the SELECT a backup dumps a table with. MySQL runs
// init_connect for the customer's logins; the platform's administrators skip it and MOCO's own logins get none.
func MySQLStatementBudget(ms int64) string {
	return mysqlStatementBudgetPrefix + strconv.FormatInt(ms, 10) + ")"
}
