package service

import (
	"cmp"
	"log"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
	"github.com/excalibase/provisioning-poc/internal/platformsql"
)

// maxLogLines is the most lines one search returns, from Loki or the pod log.
const maxLogLines = 5000

// clampLogLines is how many lines one search returns, from Loki or the pod log.
func clampLogLines(lines int) int {
	if lines <= 0 {
		return 100
	}
	return min(lines, maxLogLines)
}

// logFetchLines is how many lines a read asks a source for. A search with a term asks for the whole cap, because
// the term filters after the lines are redacted and may drop most of them; the answer is cut to the lines asked
// for once it is filtered.
func logFetchLines(search LogSearch) int {
	if search.Term != "" {
		return maxLogLines
	}
	return clampLogLines(search.Lines)
}

// publicLogLines is what a customer may read of a source's raw lines: the database's own text (EXC-1080), with what
// customerText hides taken out, and then the term filters what is left, so a search cannot tell a hidden word from an absent one (EXC-1072).
// newestFirst says which end of the lines is the newest, the end the cut keeps.
func publicLogLines(raw string, search LogSearch, newestFirst bool) string {
	logged := runtimeLogError.ReplaceAllString(raw, "")
	shown := filterLogLines(customerText(customerLogLines(logged, search.singleHost, (*logReader).customer, newestFirst)), search.Term)
	if shown == "" && search.Term == "" && logged != raw {
		return logsGone + "\n"
	}
	return cutLogLines(shown, clampLogLines(search.Lines), newestFirst)
}

// storedLine is a line as the source wrote it: the collector stores each with its newline (EXC-1266).
func storedLine(line string) string {
	return strings.TrimRight(line, "\r\n")
}

// logPollOverlap has a poll read the last seconds again, so a line a slower stream delivers late is not missed;
// the caller drops what it already holds.
const logPollOverlap = 30 * time.Second

// fromLastLine narrows a poll's window to what is new since its last line, never widening the range asked for.
func (s LogSearch) fromLastLine(now time.Time) LogSearch {
	if s.After.IsZero() {
		return s
	}
	window := s.Since
	if window <= 0 {
		window = defaultLogSearchWindow
	}
	s.Since = min(window, max(now.Sub(s.After), 0)+logPollOverlap)
	return s
}

// databaseLinesOnly has the store leave out the lines the reader would drop, so a read's limit counts the database's
// own. The reader still judges every line. Only a record's own fields can match: inside a message a quote is escaped.
func databaseLinesOnly(selector string, inst *domain.DatabaseInstance) string {
	switch {
	case inst.DeploymentMode == domain.ModeDocker:
		return selector + " != " + strconv.Quote(platformsql.Marker)
	case inst.DBType == domain.MySQL:
		return selector + " !~ " + strconv.Quote(mysqlPlatformAccount.String())
	}
	return selector + " |~ " + strconv.Quote(cnpgDatabaseLine) + " !~ " + strconv.Quote(cnpgPlatformRecord)
}

// cnpgDatabaseLine is a plain line, or one CloudNativePG logs for PostgreSQL or pgaudit.
const cnpgDatabaseLine = `^[^{]|"logger":"(` + cnpgPostgresLogger + `|` + cnpgAuditLogger + `)"`

// cnpgPlatformRecord is ofThePlatform as the stored line writes it.
var cnpgPlatformRecord = `"backend_type":"walsender"|"user_name":"(` + quotedAlternatives(platformLogRoles) +
	`|held_restore_[0-9a-f]{16})"`

// quotedAlternatives is a regular expression's choice between the words, each taken literally.
func quotedAlternatives(words []string) string {
	quoted := make([]string, len(words))
	for i, word := range words {
		quoted[i] = regexp.QuoteMeta(word)
	}
	return strings.Join(quoted, "|")
}

// readShown asks a source for the first lines of a search. Lines that are not the customer's are left out after the
// read, so when the source had more and fewer than asked are left, it is read once more for the whole cap. read
// answers the raw text and how many lines the source gave.
func readShown(search LogSearch, first int, newestFirst bool, read func(limit int) (string, int, error)) (string, error) {
	raw, got, err := read(first)
	if err != nil {
		return "", err
	}
	shown := publicLogLines(raw, search, newestFirst)
	if !search.After.IsZero() || got < first || first >= maxLogLines || strings.Count(shown, "\n") >= clampLogLines(search.Lines) {
		return shown, nil
	}
	raw, _, err = read(maxLogLines)
	if err != nil {
		log.Printf("logs: the longer read failed, answering the shorter: %v", err)
		return shown, nil
	}
	return publicLogLines(raw, search, newestFirst), nil
}

// filterLogLines keeps the lines containing term, ignoring case.
func filterLogLines(logs, term string) string {
	if term == "" {
		return logs
	}
	needle := strings.ToLower(term)
	var sb strings.Builder
	for _, line := range strings.Split(logs, "\n") {
		if line != "" && strings.Contains(strings.ToLower(line), needle) {
			sb.WriteString(line)
			sb.WriteByte('\n')
		}
	}
	return sb.String()
}

// cutLogLines keeps at most n lines: the first n when the newest come first, else the last n.
func cutLogLines(logs string, n int, newestFirst bool) string {
	lines := strings.SplitAfter(strings.TrimSuffix(logs, "\n"), "\n")
	if len(lines) <= n {
		return logs
	}
	kept := lines[:n]
	if !newestFirst {
		kept = lines[len(lines)-n:]
	}
	return strings.TrimSuffix(strings.Join(kept, ""), "\n") + "\n"
}

// newestFirstText is the lines of Loki's [time, line] pairs, newest first. The same line at the same time is one line:
// the store can hold it in two streams whose labels differ.
func newestFirstText(values [][]string) string {
	pairs := slices.DeleteFunc(values, func(v []string) bool { return len(v) < 2 })
	at := func(pair []string) int64 {
		ns, _ := strconv.ParseInt(pair[0], 10, 64)
		return ns
	}
	slices.SortStableFunc(pairs, func(a, b []string) int { return cmp.Compare(at(b), at(a)) })
	var sb strings.Builder
	seen := make(map[[2]string]bool, len(pairs))
	for _, pair := range pairs {
		key := [2]string{pair[0], storedLine(pair[1])}
		if seen[key] {
			continue
		}
		seen[key] = true
		sb.WriteString(storedLine(pair[1]))
		sb.WriteByte('\n')
	}
	return sb.String()
}
