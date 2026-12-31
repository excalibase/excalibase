package service

import (
	"errors"
	"regexp"
	"strings"
)

// mysqlDumpShell defines dump_mysql, the one way the platform runs mysqldump. Up to 8.4 it never ends on an event with
// ";;" anywhere in it: looking for a longer delimiter, it raises the limit instead of the length (EXC-1404). So each
// database is asked first and such an event is named. The limit ends the process inside the container too, for an
// event made while the dump runs and for a caller that is gone.
//
//	dump_mysql <limit> <number of login arguments> <databases, one a line> <login arguments> <dump arguments>
const mysqlDumpShell = `dump_mysql() {
  local limit=$1 logins=$2 databases=$3 database found; shift 3
  while IFS= read -r database; do
    found=$(mysql "${@:1:logins}" --default-character-set=utf8mb4 --database="$database" -NBe "SELECT CONCAT(event_schema, '.', event_name) FROM information_schema.events WHERE event_schema = DATABASE() AND INSTR(CONCAT_WS(' ', event_name, event_comment, definer, event_definition), ';;') > 0 ORDER BY event_name LIMIT 10") || return 1
    [ -z "$found" ] || { echo "Two semicolons in a row (;;) stop the backup. They are in the name, comment, definer or text of: ${found//$'\n'/, }. Change or drop the scheduled event, then use \"Back up now\"." >&2; return 1; }
  done <<< "$databases"
  timeout -k 10 "$limit" mysqldump "$@"
}
`

var mysqlEventSentence = regexp.MustCompile(`Two semicolons in a row .*? then use "Back up now"\.`)

// MySQLEventRefusal is a dump not taken because of the customer's own event; its text is dump_mysql's, for the customer.
type MySQLEventRefusal struct{ sentence string }

func (r *MySQLEventRefusal) Error() string { return r.sentence }

// asEventRefusal is err, or the refusal its command wrote.
func asEventRefusal(err error) error {
	if sentence := mysqlEventSentence.FindString(err.Error()); sentence != "" {
		return &MySQLEventRefusal{sentence: sentence}
	}
	return err
}

// firstBackupRefusal is what a restore or a copy says when the backup it takes first was refused, and whether it has
// words for it. Only the customer can change an event; a stopped project's customer cannot, so refuseUncopied does not ask here.
func firstBackupRefusal(err error) (string, bool) {
	var event *MySQLEventRefusal
	if errors.As(err, &event) {
		return "A backup is taken first and could not be, so nothing was changed. " + event.Error(), true
	}
	return backupRoomWords(err)
}

// namingTheEvent is said, what a pause or a deletion answers without its backup, with the event that stopped the backup.
func namingTheEvent(said, cause error) error {
	var event *MySQLEventRefusal
	if !errors.As(cause, &event) {
		return said
	}
	var last *LastBackupError
	if errors.As(said, &last) {
		return &LastBackupError{Text: last.Text + eventReasonStart + event.Error()}
	}
	return &automaticRetry{said, strings.TrimSuffix(said.Error(), ".") + "." + eventReasonStart + event.Error()}
}

// eventReasonStart stands between such an answer and the event's sentence.
const eventReasonStart = " Why: "

// WithoutEventReason splits the event's sentence from the answer before it; false when text ends with none.
func WithoutEventReason(text string) (string, bool) {
	found := eventReason.FindStringSubmatch(text)
	if found == nil {
		return text, false
	}
	return found[1], true
}

var eventReason = regexp.MustCompile(`^(.+?)` + eventReasonStart + mysqlEventSentence.String() + `$`)
