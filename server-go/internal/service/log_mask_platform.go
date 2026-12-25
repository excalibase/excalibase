package service

import (
	"regexp"
	"strings"
)

const (
	privateAddress = `(?:10\.\d{1,3}|172\.(?:1[6-9]|2\d|3[01])|192\.168)\.\d{1,3}\.\d{1,3}`
	addressMark    = "[internal address]"
	// platformPath is a file of the database's operator (/controller, CloudNativePG's scratch directory) or of
	// the single host's WAL archive.
	platformPath = `(?:/controller/(?:manager|log|certificates|run|tmp|wal[a-z-]*)\b|/walarchive\b)`
)

var (
	// PostgreSQL follows a failed archive_command with the command (src/backend/archive/shell_archive.c).
	archiveDetail = regexp.MustCompile(`(?m)The failed archive command was: .*?(\s(?:HINT|CONTEXT|STATEMENT):|$)`)
	entryLabel    = regexp.MustCompile(`(?:DETAIL|HINT|CONTEXT|STATEMENT):\s+`)
	platformFile  = regexp.MustCompile(platformPath + `(?:/[^\s"':]*)?`)
)

var platformPatterns = []struct {
	pattern *regexp.Regexp
	replace string
}{
	{regexp.MustCompile(`(parameter "(?:archive_command|restore_command|archive_cleanup_command|recovery_end_command|primary_conninfo|ssl_[a-z_]+_file)" changed to ")[^"]*"`), `${1}[hidden]"`},
	{regexp.MustCompile(`\b[a-z0-9](?:[a-z0-9.-]*[a-z0-9])?\.svc(?:\.cluster\.local)?\b`), "[internal host]"},
	// The names CloudNativePG gives a cluster's instances, services and replication slots.
	{regexp.MustCompile(`\b(?:[a-z0-9]+(?:-[a-z0-9]+)*-postgres-(?:rw|ro|r|\d+)|_cnpg_[a-z0-9_]+)\b`), "[database instance]"},
	{regexp.MustCompile(`\bstreaming_replica\b`), "[platform role]"},
	// A private address is hidden only where PostgreSQL names a connection's end, not in the customer's data.
	{regexp.MustCompile(`(\bhost(?:addr)?=|\bclient=|\bhost "|server at ")` + privateAddress), "${1}" + addressMark},
	// MySQL names a connection's end as 'user'@'address', host: 'address' or IP address 'address'.
	{regexp.MustCompile(`('@'|\bhost: '|\bIP address ')` + privateAddress), "${1}" + addressMark},
	{regexp.MustCompile(`\(` + privateAddress + `\)(, port)`), "(" + addressMark + ")${1}"},
}

// hidePlatform takes the platform's commands, files, hosts and instances, and the server's own files, out of
// database log lines.
func hidePlatform(text string) string {
	text = archiveDetail.ReplaceAllString(text, "the platform's archive command failed${1}")
	lines := strings.Split(text, "\n")
	for i := range lines {
		lines[i] = hidePlatformCommands(lines[i])
	}
	text = strings.Join(lines, "\n")
	for _, step := range platformPatterns {
		text = step.pattern.ReplaceAllString(text, step.replace)
	}
	return hideServerWords(platformFile.ReplaceAllString(text, "[platform file]"))
}

// hidePlatformCommands replaces a DETAIL or CONTEXT that names a platform file, such as the operator's command.
func hidePlatformCommands(line string) string {
	labels := entryLabel.FindAllStringIndex(line, -1)
	for i := len(labels) - 1; i >= 0; i-- {
		label := line[labels[i][0]:labels[i][1]]
		if !strings.HasPrefix(label, "DETAIL") && !strings.HasPrefix(label, "CONTEXT") {
			continue
		}
		end := len(line)
		if i+1 < len(labels) {
			end = labels[i+1][0]
		}
		body := strings.TrimRight(line[labels[i][1]:end], " ")
		if platformFile.MatchString(body) {
			line = line[:labels[i][1]] + "a platform command" + line[labels[i][1]+len(body):]
		}
	}
	return line
}
