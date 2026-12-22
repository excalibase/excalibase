package service

import (
	"strings"
	"testing"
)

// shownAlone is what a search shows of one raw line.
func shownAlone(raw string) string {
	return strings.TrimSuffix(publicLogLines(raw+"\n", LogSearch{Lines: 10}, false), "\n")
}

func TestPasswordsAreMaskedInCustomerLines(t *testing.T) {
	for name, c := range map[string]struct{ raw, want string }{
		"alter role":            {`LOG: statement: ALTER ROLE app WITH PASSWORD 'S3cret!pw';`, `LOG: statement: ALTER ROLE app WITH PASSWORD '***';`},
		"create user any case":  {`create user bob Encrypted pAsSwOrD 'pw' valid until '2027-01-01'`, `create user bob Encrypted pAsSwOrD '***' valid until '2027-01-01'`},
		"doubled quote":         {`ALTER USER a PASSWORD 'it''s secret' LOGIN`, `ALTER USER a PASSWORD '***' LOGIN`},
		"E string":              {`ALTER ROLE a PASSWORD E'it\'s\\secret' LOGIN`, `ALTER ROLE a PASSWORD '***' LOGIN`},
		"unicode string":        {`ALTER ROLE a PASSWORD U&'secret' LOGIN`, `ALTER ROLE a PASSWORD '***' LOGIN`},
		"dollar quoted":         {`ALTER ROLE a PASSWORD $$se'cr et$$ LOGIN`, `ALTER ROLE a PASSWORD '***' LOGIN`},
		"tagged dollar quoted":  {`ALTER ROLE a PASSWORD $p1$se$$cret$p1$ LOGIN`, `ALTER ROLE a PASSWORD '***' LOGIN`},
		"no space":              {`ALTER ROLE a PASSWORD'secret'`, `ALTER ROLE a PASSWORD'***'`},
		"block comment between": {`ALTER ROLE a PASSWORD /* x */ 'secret'`, `ALTER ROLE a PASSWORD /* x */ '***'`},
		"line comment between":  {`ALTER ROLE a PASSWORD -- x 'secret'`, `ALTER ROLE a PASSWORD '***'`},
		"continued literal":     {"ALTER ROLE a PASSWORD 'sec'\n\t'ret' LOGIN", "ALTER ROLE a PASSWORD '***' LOGIN"},
		"over two stderr lines": {"STATEMENT:  ALTER ROLE a PASSWORD\n\t'secret'", "STATEMENT:  ALTER ROLE a PASSWORD\n\t'***'"},
		"cut before it closes":  {`ALTER ROLE a PASSWORD 'secr`, `ALTER ROLE a PASSWORD '***'`},
		"dollar cut off":        {`ALTER ROLE a PASSWORD $$secr`, `ALTER ROLE a PASSWORD '***'`},
		"quoted inside a string": {`DO $$ BEGIN EXECUTE 'ALTER ROLE a PASSWORD ''secret'''; END $$`,
			`DO $$ BEGIN EXECUTE 'ALTER ROLE a PASSWORD '***'`},
		"conninfo":            {`CREATE SUBSCRIPTION s CONNECTION 'host=db.example.com password=secret dbname=app' PUBLICATION p`, `CREATE SUBSCRIPTION s CONNECTION 'host=db.example.com password=*** dbname=app' PUBLICATION p`},
		"conninfo quoted":     {`conninfo: PassWord = 'se cr\'et' dbname=app`, `conninfo: PassWord = '***' dbname=app`},
		"conninfo in SQL":     {`SELECT dblink('password=''se cret'' dbname=app')`, `SELECT dblink('password='***'`},
		"connection URI":      {`CONNECTION 'postgresql://app:s3cr3t@db.example.com/app'`, `CONNECTION 'postgresql://app:***@db.example.com/app'`},
		"null stays":          {`ALTER ROLE a PASSWORD NULL`, `ALTER ROLE a PASSWORD NULL`},
		"words stay":          {`FATAL: password authentication failed for user "a"; SET password_encryption = 'scram-sha-256'`, `FATAL: password authentication failed for user "a"; SET password_encryption = 'scram-sha-256'`},
		"next line untouched": {"PASSWORD 'open\nLOG:  checkpoint 'done'", "PASSWORD '***'\nLOG:  checkpoint 'done'"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := shownAlone(c.raw); got != c.want {
				t.Errorf("got  %q\nwant %q", got, c.want)
			}
		})
	}
}

const alterRoleRecord = `{"level":"info","ts":"t","logger":"postgres","msg":"record","logging_pod":"proj-a-postgres-1","record":{"log_time":"T UTC","process_id":"1","error_severity":"ERROR","message":"statement: ALTER ROLE app WITH PASSWORD 'S3cret!pw'","query":"ALTER ROLE app WITH PASSWORD 'S3cret!pw'"}}`

const alterRoleShown = `T UTC [1] ERROR: statement: ALTER ROLE app WITH PASSWORD '***' STATEMENT: ALTER ROLE app WITH PASSWORD '***'`

// The Logs page and search, then a drain, each from the record CloudNativePG prints.
func TestAlterRolePasswordIsMaskedOnEveryPath(t *testing.T) {
	if got := shownAlone(alterRoleRecord); got != alterRoleShown {
		t.Errorf("page showed %q", got)
	}
	if got := publicLogLines(alterRoleRecord+"\n", LogSearch{Lines: 10, Term: "S3cret"}, false); got != "" {
		t.Errorf("a search for the password found %q", got)
	}
	_, _, batches := drainThrough(t, alterRoleRecord)
	if len(batches) != 1 || len(batches[0].Lines) != 1 || batches[0].Lines[0].Line != alterRoleShown {
		t.Fatalf("batches = %+v", batches)
	}
}

// The wrapper the gateway image adds around the gateway (charts/documentdb-gateway/gateway_guard.sh).
func TestGatewayGuardLinesAreDropped(t *testing.T) {
	guard := []string{
		"gateway guard: armed: this instance is the primary",
		`gateway guard: role probe failing: psql: error: connection to server at "localhost" (::1), port 5432 failed`,
		"gateway guard: role probe recovered",
		"gateway guard: Postgres has not answered for 15s, ending client connections",
	}
	raw := strings.Join(append(guard, "gateway listening"), "\n") + "\n"
	if got := publicLogLines(raw, LogSearch{Lines: 10}, false); got != "gateway listening\n" {
		t.Errorf("got %q", got)
	}
	_, _, batches := drainThrough(t, append(guard, "gateway listening")...)
	if len(batches) != 1 || len(batches[0].Lines) != 1 || batches[0].Lines[0].Line != "gateway listening" {
		t.Fatalf("batches = %+v", batches)
	}
}

// The DETAIL is PostgreSQL's (src/backend/archive/shell_archive.c, REL_17_STABLE) and the command is
// CloudNativePG's archive_command (pkg/postgres/configuration.go, v1.31.0).
const (
	archiveFailed = `{"level":"info","ts":"t","logger":"postgres","msg":"record","record":{"log_time":"T UTC","process_id":"1","error_severity":"LOG","message":"archive command failed with exit code 1","detail":"The failed archive command was: /controller/manager wal-archive --log-destination /controller/log/postgres.json pg_wal/000000010000000000000003"}}`
	archiveShown  = `T UTC [1] LOG: archive command failed with exit code 1 DETAIL: the platform's archive command failed`
)

func TestThePlatformsCommandsAreHidden(t *testing.T) {
	for name, c := range map[string]struct{ raw, want string }{
		"CloudNativePG archive": {archiveFailed, archiveShown},
		"single host archive": {`2026-12-21 05:00:00 UTC [9] DETAIL:  The failed archive command was: cp pg_wal/0001 /walarchive/0001.part`,
			`2026-12-21 05:00:00 UTC [9] DETAIL:  the platform's archive command failed`},
		"context before statement": {`ERROR: x CONTEXT: running /controller/manager wal-restore STATEMENT: select 1`,
			`ERROR: x CONTEXT: a platform command STATEMENT: select 1`},
		"setting changed":               {`LOG: parameter "restore_command" changed to "/controller/manager wal-restore %f %p"`, `LOG: parameter "restore_command" changed to "[hidden]"`},
		"conninfo changed":              {`LOG: parameter "primary_conninfo" changed to "host=proj-a-postgres-rw user=streaming_replica"`, `LOG: parameter "primary_conninfo" changed to "[hidden]"`},
		"platform file":                 {`FATAL: could not load "/controller/certificates/server.key": denied`, `FATAL: could not load "[platform file]": denied`},
		"the customer's own path stays": {`STATEMENT: select '/controller/users'`, `STATEMENT: select '/controller/users'`},
		"service host":                  {`could not translate host name "minio.storage.svc.cluster.local" to address`, `could not translate host name "[internal host]" to address`},
		"short service":                 {`connect to nats.platform.svc:4222`, `connect to [internal host]:4222`},
		"cluster service and address": {`connection to server at "proj-a-postgres-rw" (10.43.7.9), port 5432 failed`,
			`connection to server at "[database instance]" ([internal address]), port 5432 failed`},
		"pod":               {`LOG: standby "proj-a-postgres-2" is now a synchronous standby`, `LOG: standby "[database instance]" is now a synchronous standby`},
		"replication slot":  {`LOG: acquired replication slot "_cnpg_proj_a_postgres_2"`, `LOG: acquired replication slot "[database instance]"`},
		"client address":    {`LOG: connection received: host=10.42.1.7 port=51000`, `LOG: connection received: host=[internal address] port=51000`},
		"pg_hba":            {`FATAL: no pg_hba.conf entry for host "172.18.0.4", user "a"`, `FATAL: no pg_hba.conf entry for host "[internal address]", user "a"`},
		"public client":     {`LOG: connection received: host=203.0.113.9 port=1`, `LOG: connection received: host=203.0.113.9 port=1`},
		"the customer's ip": {`DETAIL: Key (ip)=(10.1.2.3) already exists.`, `DETAIL: Key (ip)=(10.1.2.3) already exists.`},
	} {
		t.Run(name, func(t *testing.T) {
			if got := shownAlone(c.raw); got != c.want {
				t.Errorf("got  %q\nwant %q", got, c.want)
			}
		})
	}
}

func TestADrainHidesThePlatformsCommands(t *testing.T) {
	_, _, batches := drainThrough(t, archiveFailed)
	if len(batches) != 1 || len(batches[0].Lines) != 1 || batches[0].Lines[0].Line != archiveShown {
		t.Fatalf("batches = %+v", batches)
	}
}
