package service

import (
	"encoding/json"
	"strings"
)

// The loggers whose records are the customer's; CloudNativePG names PostgreSQL's as it names its container.
const (
	cnpgPostgresLogger = postgresContainer
	cnpgAuditLogger    = "pgaudit"
)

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
	ProcessID string       `json:"process_id"`
	Severity  string       `json:"error_severity"`
	Message   string       `json:"message"`
	Detail    string       `json:"detail"`
	Hint      string       `json:"hint"`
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

// customerLogLine is what a customer reads of one line of a database's log, and whether they read it at all
// (EXC-1080). Of CloudNativePG's JSON only PostgreSQL's and pgaudit's records are theirs, as plain text; the
// operator's own lines are not. A line that is not that JSON is returned unchanged.
func customerLogLine(raw string) (string, bool) {
	if !strings.HasPrefix(raw, "{") {
		return raw, true
	}
	var line cnpgLine
	if err := json.Unmarshal([]byte(raw), &line); err != nil || !line.fromCNPG() {
		return raw, true
	}
	if line.Msg != "record" || line.Record == nil || (line.Logger != cnpgPostgresLogger && line.Logger != cnpgAuditLogger) {
		return "", false
	}
	return line.Record.text(), true
}

func (l cnpgLine) fromCNPG() bool {
	return l.Level != "" && l.Msg != "" && (l.Logger != "" || l.LoggingPod != "")
}

// text is the record on one line, so its time and severity stay with all of it. Studio reads both from here.
func (r cnpgRecord) text() string {
	message := r.Message
	if r.Audit != nil && r.Audit.AuditType != "" {
		message = r.Audit.text()
	}
	text := r.LogTime + " [" + r.ProcessID + "] " + r.Severity + ": " + message
	if r.Detail != "" {
		text += " DETAIL: " + r.Detail
	}
	if r.Hint != "" {
		text += " HINT: " + r.Hint
	}
	return strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ").Replace(text)
}

func (a pgauditPart) text() string {
	return "AUDIT: " + strings.Join([]string{a.AuditType, a.StatementID, a.SubstatementID, a.Class, a.Command,
		a.ObjectType, a.ObjectName, a.Statement, a.Parameter}, ",")
}

// customerLogLines applies customerLogLine to each line, leaving out those that are not the customer's.
func customerLogLines(raw string) string {
	var sb strings.Builder
	for _, line := range strings.SplitAfter(raw, "\n") {
		text, ended := strings.CutSuffix(line, "\n")
		shown, keep := customerLogLine(text)
		if !keep {
			continue
		}
		sb.WriteString(shown)
		if ended {
			sb.WriteByte('\n')
		}
	}
	return sb.String()
}
