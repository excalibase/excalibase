package service

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/pgroles"
	"github.com/excalibase/provisioning-poc/internal/platformsql"
)

// platformLogRoles are the logins only the platform uses: the roles its schemas trust (not those a customer holds
// the password of) and CloudNativePG's metrics role (warmpool/activity_kube.go:34).
var platformLogRoles = append(pgroles.PlatformSchemaRoles(), "cnpg_metrics_exporter")

// heldRestoreLogin is the login a held restore makes for itself (held_backup_restore_commands.go:36).
var heldRestoreLogin = regexp.MustCompile(`^held_restore_[0-9a-f]{16}$`)

// The loggers whose records are the customer's; CloudNativePG names PostgreSQL's as it names its container.
const (
	cnpgPostgresLogger = postgresContainer
	cnpgAuditLogger    = "pgaudit"
)

// cnpgStart is how every line CloudNativePG wraps starts, also one cut too short to parse.
const cnpgStart = `{"level":"`

// stderrSeverity is how PostgreSQL's own stderr line starts, with or without its time and pid.
var stderrSeverity = regexp.MustCompile(`^(?:[^\["']*\[\d+\] )?(?:LOG|WARNING|ERROR|FATAL|PANIC):\s`)

// loggingCollectorStartUp are the two severity lines every start prints before the log moves to the collector, as
// read on staging. Their two HINT lines carry no severity listed above.
var loggingCollectorStartUp = []string{
	"LOG:  redirecting log output to logging collector process",
	"LOG:  ending log output to stderr",
}

// cnpgLine is the JSON wrapper CloudNativePG puts around everything its postgres container prints.
type cnpgLine struct {
	Level      string      `json:"level"`
	Logger     string      `json:"logger"`
	Msg        string      `json:"msg"`
	LoggingPod string      `json:"logging_pod"`
	Record     *cnpgRecord `json:"record"`
}

// cnpgRecord is the part of a PostgreSQL or pgaudit log record a customer reads.
type cnpgRecord struct {
	LogTime   string       `json:"log_time"`
	UserName  string       `json:"user_name"`
	Database  string       `json:"database_name"`
	Backend   string       `json:"backend_type"`
	ProcessID string       `json:"process_id"`
	Severity  string       `json:"error_severity"`
	Message   string       `json:"message"`
	Detail    string       `json:"detail"`
	Hint      string       `json:"hint"`
	Query     string       `json:"query"`
	Audit     *pgauditPart `json:"audit"`
}

type pgauditPart struct {
	AuditType      string `json:"audit_type"`
	StatementID    string `json:"statement_id"`
	SubstatementID string `json:"substatement_id"`
	Class          string `json:"class"`
	Command        string `json:"command"`
	ObjectType     string `json:"object_type"`
	ObjectName     string `json:"object_name"`
	Statement      string `json:"statement"`
	Parameter      string `json:"parameter"`
}

// logReader reads one server's lines in the order it wrote them, so a statement's later lines go with its first.
type logReader struct {
	// singleHost is the project's mode: there the lines are plain.
	singleHost bool
	// platform is whose the last first line was; unfinished, that it broke off before its severity.
	platform, unfinished bool
}

// customerLogLine is what a customer reads of one line of a database's log, and whether they read it at all
// (EXC-1080). The platform's own records and statements are not theirs.
func customerLogLine(raw string, singleHost bool) (string, bool) {
	return (&logReader{singleHost: singleHost}).customer(raw)
}

// auditLogLine is customerLogLine for the audit trail, whose records also say who ran them and where (EXC-1138).
func auditLogLine(raw string, singleHost bool) (string, bool) {
	return (&logReader{singleHost: singleHost}).audit(raw)
}

func (r *logReader) customer(raw string) (string, bool) { return r.line(raw, cnpgRecord.text) }

func (r *logReader) audit(raw string) (string, bool) { return r.line(raw, cnpgRecord.auditText) }

func (r *logReader) line(raw string, render func(cnpgRecord) string) (string, bool) {
	text, keep := databaseLogLine(raw, render)
	if !keep || (r.singleHost && r.ofThePlatformPlain(raw)) {
		return "", false
	}
	return text, true
}

// ofThePlatformPlain is a single host's plain line of the platform's own. A later line of a statement starts with
// a tab. A line with its time and no severity is shown, and so is what follows it.
func (r *logReader) ofThePlatformPlain(raw string) bool {
	switch {
	case strings.HasPrefix(raw, cnpgStart):
		return false
	case strings.TrimSpace(raw) == "":
		return r.platform // a blank line says nothing of whose the statement is
	case strings.HasPrefix(raw, "\t"):
		return r.platform
	case r.unfinished:
		r.platform, r.unfinished = false, false
	default:
		r.unfinished = singleHostStart.MatchString(raw) && !singleHostLine.MatchString(raw)
		r.platform = !r.unfinished && platformFirstLine(raw)
	}
	return r.platform
}

// singleHostStart is how PostgreSQL's plain line starts; singleHostLine adds the login, where the process has
// one (provisioner.SingleHostLogLinePrefix), and the severity.
const (
	plainStart    = `^\d{4}-\d\d-\d\d [0-9:.]+ \S+ \[\d+\] `
	plainSeverity = `(?:DEBUG[1-5]?|LOG|INFO|NOTICE|WARNING|ERROR|FATAL|PANIC|STATEMENT|DETAIL|HINT|CONTEXT|QUERY|LOCATION):  `
)

var (
	singleHostStart = regexp.MustCompile(plainStart)
	singleHostLine  = regexp.MustCompile(plainStart + `(?:(.*?) )??` + plainSeverity)
	anotherSeverity = regexp.MustCompile(`\b` + plainSeverity)
)

// platformFirstLine judges a line that starts a message. A line that names its login is the platform's only when
// that login is exactly one of ours, as for a Kubernetes record. A line that names none, from a database not yet
// reloaded or from MySQL, is told apart by the marker. A line with a second severity is shown.
func platformFirstLine(raw string) bool {
	found := singleHostLine.FindStringSubmatchIndex(raw)
	if found == nil {
		return strings.Contains(raw, platformsql.Marker)
	}
	if anotherSeverity.MatchString(raw[found[1]:]) {
		return false
	}
	if found[2] < found[3] {
		return cnpgRecord{UserName: raw[found[2]:found[3]]}.ofThePlatform()
	}
	return strings.Contains(raw, platformsql.Marker)
}

// mysqlPlatformAccount is a connection of one of MOCO's own logins, as MySQL's error log names it; the customer's
// logins never start with moco- (provisioner/mysql_users.go).
var mysqlPlatformAccount = regexp.MustCompile(`(?:\buser: |\bsource |\buser )'moco-(?:admin|agent|repl|clone-donor|exporter|backup|readonly|writable)['@]`)

func mysqlPlatformLine(raw string) bool {
	return mysqlPlatformAccount.MatchString(raw)
}

// databaseLogLine is the database's part of a line. Of CloudNativePG's JSON only PostgreSQL's and pgaudit's
// records of the customer's sessions, and what PostgreSQL itself wrote to stderr with a severity, are theirs, as
// plain text written by render; the operator's own lines are not. A line that is not that JSON is returned
// unchanged.
func databaseLogLine(raw string, render func(cnpgRecord) string) (string, bool) {
	if mysqlPlatformLine(raw) {
		return "", false
	}
	if !strings.HasPrefix(raw, "{") {
		return raw, true
	}
	var line cnpgLine
	if err := json.Unmarshal([]byte(raw), &line); err != nil || !line.fromCNPG() {
		return raw, true
	}
	if line.Msg != "record" {
		return line.stderr()
	}
	if line.Record == nil || (line.Logger != cnpgPostgresLogger && line.Logger != cnpgAuditLogger) {
		return "", false
	}
	if line.Record.ofThePlatform() || line.Record.ofPlatformJobs() {
		return "", false
	}
	return render(*line.Record), true
}

// ofThePlatform is a record of the platform's own session. Only the platform's logins replicate.
func (r cnpgRecord) ofThePlatform() bool {
	return r.Backend == "walsender" || slices.Contains(platformLogRoles, r.UserName) ||
		heldRestoreLogin.MatchString(r.UserName)
}

// stderr is a line PostgreSQL wrote before or past its log collector, as when it crashes.
func (l cnpgLine) stderr() (string, bool) {
	if l.Logger != cnpgPostgresLogger || !stderrSeverity.MatchString(l.Msg) {
		return "", false
	}
	for _, noise := range loggingCollectorStartUp {
		if strings.HasSuffix(l.Msg, noise) {
			return "", false
		}
	}
	return oneLine(l.Msg), true
}

func oneLine(text string) string {
	return strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(text)
}

func (l cnpgLine) fromCNPG() bool {
	return l.Level != "" && l.Msg != "" && (l.Logger != "" || l.LoggingPod != "")
}

// text is the record on one line, so its time and severity stay with all of it. Studio reads both from here.
func (r cnpgRecord) text() string {
	return r.textBy("")
}

// auditText is text with the session's login and database, where the record names them.
func (r cnpgRecord) auditText() string {
	var who string
	if r.UserName != "" {
		who = "user=" + r.UserName + " "
	}
	if r.Database != "" {
		who += "db=" + r.Database + " "
	}
	return r.textBy(who)
}

func (r cnpgRecord) textBy(who string) string {
	message := r.Message
	if r.Audit != nil && r.Audit.AuditType != "" {
		message = r.Audit.text()
	}
	text := r.LogTime + " [" + r.ProcessID + "] " + who + r.Severity + ": " + message
	if r.Detail != "" {
		text += " DETAIL: " + r.Detail
	}
	if r.Hint != "" {
		text += " HINT: " + r.Hint
	}
	if r.Query != "" {
		text += " STATEMENT: " + r.Query
	}
	return oneLine(text)
}

func (a pgauditPart) text() string {
	return "AUDIT: " + strings.Join([]string{a.AuditType, a.StatementID, a.SubstatementID, a.Class, a.Command,
		a.ObjectType, a.ObjectName, a.Statement, a.Parameter}, ",")
}

// customerLogLines reads each line with customer or audit, leaving out those that are not the customer's.
// newestFirst says the lines are in reverse of the order they were written in.
func customerLogLines(raw string, singleHost bool, read func(*logReader, string) (string, bool), newestFirst bool) string {
	lines := strings.SplitAfter(raw, "\n")
	if newestFirst {
		slices.Reverse(lines)
	}
	reader := &logReader{singleHost: singleHost}
	shown := lines[:0]
	for _, line := range lines {
		text, ended := strings.CutSuffix(line, "\n")
		out, keep := read(reader, text)
		// Blank lines go (EXC-1266); they have been read, so the statement they sit in is still judged whole.
		if !keep || strings.TrimSpace(out) == "" {
			continue
		}
		if ended {
			out += "\n"
		}
		shown = append(shown, out)
	}
	if newestFirst {
		slices.Reverse(shown)
	}
	return strings.Join(shown, "")
}
