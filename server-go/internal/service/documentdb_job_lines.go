package service

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// DocumentDB schedules pg_cron jobs of the platform's own, and pg_cron logs each run; with audit on, its own
// bookkeeping is audited too (EXC-1192). Those lines are left out of what a customer reads, at read time:
// the settings that would stop them need a database restart and would silence the customer's jobs as well.
// pg_cron is loaded only for DocumentDB. A job that fails still says so.
const (
	// pgCronBackend is pg_cron's scheduling process. It has no login, so nothing it records is a person's act.
	pgCronBackend = "pg_cron launcher"
	// ownCronMessage is a run of a platform job. A completion names no command, so a customer's own CALL job,
	// or one returning one row, keeps its start and error lines and loses that one.
	ownCronMessage  = `cron job [0-9]+ (starting: (CALL|SELECT) documentdb_api_internal\.|COMMAND completed: CALL |completed: 1 row\b)`
	cronBookkeeping = `(insert into|update) cron\.job_run_details `
)

var (
	ownCronRecord = regexp.MustCompile(`^` + ownCronMessage)
	// ownCronPlainLine is the same in a single host's plain log, whose lines carry no process type.
	ownCronPlainLine = regexp.MustCompile(`LOG:  (` + ownCronMessage + `|AUDIT: SESSION,[0-9]+,[0-9]+,WRITE,[A-Z]+,,,"?` + cronBookkeeping + `)`)
)

// ofPlatformJobs is a record pg_cron wrote about the platform's jobs or its own tables.
func (r cnpgRecord) ofPlatformJobs() bool {
	if r.Backend != pgCronBackend {
		return false
	}
	return (r.Audit != nil && r.Audit.AuditType != "") || strings.HasPrefix(r.Message, "AUDIT:") || ownCronRecord.MatchString(r.Message)
}

// storedNoise matches the raw stored line of a platform job's record, whichever of the two parts comes first.
var storedNoise = func() string {
	what := `"(message|statement)":"(` + ownCronMessage + `|` + cronBookkeeping + `)`
	who := `"backend_type":"` + pgCronBackend + `"`
	return what + `.*` + who + `|` + who + `.*` + what
}()

// withoutPlatformJobs has the store leave the platform's job lines of a DocumentDB project out, so they do not
// fill the lines one search or drain batch reads.
func withoutPlatformJobs(selector string, inst *domain.DatabaseInstance) string {
	if !inst.DocumentDB {
		return selector
	}
	return selector + " !~ " + strconv.Quote(storedNoise)
}

// tailLines is how many lines of a live log a search reads: the whole cap where platform job lines are
// left out after the read.
func tailLines(search LogSearch, inst *domain.DatabaseInstance) int {
	if inst.DocumentDB {
		return maxLogLines
	}
	return logFetchLines(search)
}
