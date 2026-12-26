package service

import (
	"strings"
	"testing"
)

const mysqlLine = "2026-01-01T00:00:00.000000Z 0 [Note] [MY-010000] [Server] "

// EXC-1070: MySQL's start-up lines name the platform's instances, addresses, port and files.
func TestCustomerTextHidesWhatMySQLSaysOfThePlatform(t *testing.T) {
	cases := map[string]string{
		"Server hostname (bind-address): 'moco-proj-ab1-mysql-0'; port: 33062":                       "Server hostname (bind-address): '[database instance]'; port: [internal port]",
		"  - 'moco-proj-ab1-mysql-0' resolves to '10.0.0.5';":                                        "  - '[database instance]' resolves to '[internal address]';",
		"Server socket created on IP: '10.0.0.5'.":                                                   "Server socket created on IP: '[internal address]'.",
		"Admin interface ready for connections, address: 'moco-proj-ab1-mysql-0'  port: 33062":       "Admin interface ready for connections, address: '[database instance]'  port: [internal port]",
		"CA certificate /etc/excalibase/mysql-tls/ca.crt is self signed.":                            "CA certificate [server file] is self signed.",
		"Basedir set to /usr/local/mysql/.":                                                          "Basedir set to [server file].",
		"/usr/local/mysql/bin/mysqld: ready for connections. socket: '/run/mysqld.sock'  port: 3306": "[server file]: ready for connections. socket: '[server file]'  port: 3306",
		"X Plugin ready for connections. socket: '/tmp/mysqlx.sock''":                                "X Plugin ready for connections. socket: '[server file]''",
		"Dumping buffer pool(s) to /var/lib/mysql/data/ib_buffer_pool":                               "Dumping buffer pool(s) to [server file]",
		"replica moco-proj-ab1-mysql-replica.org1-proj-ab1.svc.cluster.local gone":                   "replica [internal host] gone",
		"connected to moco-proj-ab1-mysql-primary":                                                   "connected to [database instance]",
		"Access denied for user 'moco-agent'@'10.0.0.9' (using password: YES)":                       "Access denied for user '[platform role]'@'[internal address]' (using password: YES)",
	}
	for line, want := range cases {
		if got := customerText(mysqlLine + line); got != mysqlLine+want {
			t.Errorf("%q\n got %q\nwant %q", line, got, mysqlLine+want)
		}
	}
}

// PostgreSQL names its own files, and quotes the server rule a refused connection matched.
func TestCustomerTextHidesPostgresServerFiles(t *testing.T) {
	cases := map[string]string{
		`FATAL:  password authentication failed for user "app" DETAIL:  Connection matched file "/var/lib/postgresql/data/pgdata/pg_hba.conf" line 1: "host all all all trust"`: `FATAL:  password authentication failed for user "app" DETAIL:  Connection matched a server rule`,
		`LOG:  could not open file "/var/lib/postgresql/data/pgdata/pg_wal/000000010000000000000001": No such file`:                                                             `LOG:  could not open file "[server file]": No such file`,
		`LOG:  listening on Unix socket "/controller/run/.s.PGSQL.5432"`:                                                                                                        `LOG:  listening on Unix socket "[platform file]"`,
		`LOG:  listening on Unix socket "/var/run/postgresql/.s.PGSQL.5432"`:                                                                                                    `LOG:  listening on Unix socket "[server file]"`,
		`ERROR:  could not load library "/usr/lib/postgresql/17/lib/x.so"`:                                                                                                      `ERROR:  could not load library "[server file]"`,
		`ERROR:  permission denied STATEMENT:  select pg_read_file('/var/lib/postgresql/data/x')`:                                                                               `ERROR:  permission denied STATEMENT:  select pg_read_file('/var/lib/postgresql/data/x')`,
	}
	for line, want := range cases {
		if got := customerText(line); got != want {
			t.Errorf("%q\n got %q\nwant %q", line, got, want)
		}
	}
}

// What a customer wrote stays as written: their statements, their rows and their own paths.
func TestCustomerTextLeavesCustomerWritingAsItIs(t *testing.T) {
	for _, line := range []string{
		"LOG:  statement: insert into notes values ('/etc/mysql/my.cnf', 'moco')",
		"ERROR:  duplicate key value DETAIL:  Key (path)=(/var/lib/mysql/a) already exists.",
		"ERROR:  null value DETAIL:  Failing row contains (1, /usr/local/mysql/b).",
		"ERROR:  boom STATEMENT:  select\n\t'/var/lib/postgresql/data' as path",
		"LOG:  execute s1: select '/etc/postgresql/x'",
		"ERROR:  relation \"files\" has path /home/me/var/lib/mysql/x",
		"LOG:  user moco-fan said port: 330620",
		"LOG:  AUDIT: SESSION,1,1,WRITE,INSERT,,,insert into t values ('/etc/mysql/my.cnf'),<none>",
		"LOG:  AUDIT: SESSION,1,1,READ,SELECT,,,select 'moco-a-mysql-0 port: 33062',<none>",
		"LOG:  duration: 1 ms  parse <unnamed>: select '/var/lib/mysql/a'",
		"LOG:  duration: 1 ms  bind S_1/C_2: select '/var/lib/mysql/a'",
		"LOG:  duration: 1 ms  execute fetch from s1: select '/var/lib/mysql/a'",
		"ERROR:  boom DETAIL:  parameters: $1 = '/usr/local/mysql/z'",
		"ERROR:  boom DETAIL:  Parameters: $1 = 'moco-a-mysql-0'",
		"ERROR:  boom CONTEXT:  SQL statement \"select '/etc/excalibase/q'\"",
		"ERROR:  boom CONTEXT:  COPY t, line 1: \"on IP: '10.0.0.5' /var/lib/mysql/a\"",
		"ERROR:  deadlock detected DETAIL:  Process 1 waits; Process 1: select '/run/postgresql/abc'",
		"ERROR:  boom HINT:  look in /usr/share/mysql/x",
		"NOTICE:  my path is /run/postgresql/abc",
		"SQL statement \"select '/etc/excalibase/q'\"",
		"STATEMENT:  select 'moco-a-mysql-0', 'port: 33062', 'moco-agent', '/etc/mysql/x'",
		"2026-01-01 00:00:00.000 UTC [1] LOG:  duration: 1 ms  statement: select 1\n\t, '/var/lib/mysql/a'",
		"\t'/var/lib/postgresql/data' as path",
	} {
		if got := customerText(line); got != line {
			t.Errorf("changed:\n%q\n%q", line, got)
		}
	}
	if got := customerText(strings.Repeat("a", 10)); got != "aaaaaaaaaa" {
		t.Errorf("got %q", got)
	}
}

// Our own words in front of what the customer wrote are still hidden.
func TestCustomerTextHidesOurNamesBeforeCustomerWriting(t *testing.T) {
	line := `LOG:  moco-proj-ab1-mysql-0 refused STATEMENT:  select 'moco-proj-ab1-mysql-0'`
	want := `LOG:  [database instance] refused STATEMENT:  select 'moco-proj-ab1-mysql-0'`
	if got := customerText(line); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// EXC-1070: a settings reload names the operator's own setting; the customer's settings stay readable.
func TestCustomerTextHidesTheOperatorsSettings(t *testing.T) {
	cases := map[string]string{
		`LOG:  parameter "cnpg.config_sha256" changed to "d55f0a"`:                                  `LOG:  parameter "[platform setting]" changed to "[hidden]"`,
		`LOG:  parameter "cnpg.config_sha256" removed from configuration file, reset to default`:    `LOG:  parameter "[platform setting]" removed from configuration file, reset to default`,
		`LOG:  parameter "cnpg.config_sha256" cannot be changed without restarting the server`:      `LOG:  parameter "[platform setting]" cannot be changed without restarting the server`,
		`LOG:  connection authorized: user=app database=app application_name=cnpg_metrics_exporter`: `LOG:  connection authorized: user=app database=app application_name=[platform setting]`,
		`LOG:  parameter "work_mem" changed to "8MB"`:                                               `LOG:  parameter "work_mem" changed to "8MB"`,
		`LOG:  statement: select 'cnpg.config_sha256', 'cnpg_x'`:                                    `LOG:  statement: select 'cnpg.config_sha256', 'cnpg_x'`,
		`ERROR:  relation "my_cnpg.notes" does not exist`:                                           `ERROR:  relation "my_cnpg.notes" does not exist`,
	}
	for line, want := range cases {
		if got := customerText(line); got != want {
			t.Errorf("%q\n got %q\nwant %q", line, got, want)
		}
	}
}
