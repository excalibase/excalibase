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
	// ownCronMessage is a run of a platform job. CREATE EXTENSION documentdb schedules jobs 1 to 4 before the
	// customer can reach the database, and pg_cron never gives a number out twice. A completion names no
	// command, so the number is what keeps a customer's own job whole. A platform job scheduled again gets a new
	// number and its lines show.
	ownCronMessage  = `cron job [1-4] (starting: (CALL|SELECT) documentdb_api_internal\.|COMMAND completed: CALL |completed: 1 row\b)`
	cronBookkeeping = `(insert into|update) cron\.job_run_details `
	// ownCronPlainLine is the same in a single host's plain log. It counts only where PostgreSQL starts a line
	// (provisioner.SingleHostLogLinePrefix; the scheduling process has no login): a customer's text is further along it, or on a line that starts with a tab.
	ownCronPlainLine = `^[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9:.]+ [^ ]+ \[[0-9]+\] LOG:  ` + ownCronMessage
)

var (
	ownCronRecord = regexp.MustCompile(`^` + ownCronMessage)
	ownCronPlain  = regexp.MustCompile(ownCronPlainLine)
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
// fill the lines one search or drain batch reads. A single host's stored lines are plain.
func withoutPlatformJobs(selector string, inst *domain.DatabaseInstance) string {
	if !inst.DocumentDB {
		return selector
	}
	noise := storedNoise
	if inst.DeploymentMode == domain.ModeDocker {
		noise = ownCronPlainLine
	}
	return selector + " !~ " + strconv.Quote(noise)
}

// withoutPlainJobLines is withoutPlatformJobs for a single host's container log, which no store has filtered.
func withoutPlainJobLines(logs string, inst *domain.DatabaseInstance) string {
	if !inst.DocumentDB {
		return logs
	}
	var kept strings.Builder
	for _, line := range strings.SplitAfter(logs, "\n") {
		if !ownCronPlain.MatchString(line) {
			kept.WriteString(line)
		}
	}
	return kept.String()
}

// tailLines is how many lines of a live log a search reads: the whole cap where platform job lines are
// left out after the read.
func tailLines(search LogSearch, inst *domain.DatabaseInstance) int {
	if inst.DocumentDB {
		return maxLogLines
	}
	return logFetchLines(search)
}
