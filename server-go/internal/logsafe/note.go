package logsafe

import (
	"regexp"
	"strings"
)

// noteLimit is how much of an error's text a note keeps.
const noteLimit = 500

var loginPatterns = []struct {
	pattern *regexp.Regexp
	replace string
}{
	// postgres://user:password@host, https://token@host
	{regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://)[^\s"'<>]*@`), "${1}" + secretMark + "@"},
	// what follows the question mark of an address: a signed link opens a customer's backup
	{regexp.MustCompile(`(?i)\b([a-z][a-z0-9+.-]*://[^\s"'<>?]*\?)[^\s"'<>]+`), "${1}" + secretMark},
	// user:password@tcp(host), as MySQL's driver writes it
	{regexp.MustCompile(`[^\s"'(]+:[^\s"']*@(tcp|unix)\(`), secretMark + "@${1}("},
	// password=x, "token": "x"
	{regexp.MustCompile(`(?i)((?:password|passwd|pwd|secret|token|api[-_]?key)` + keyValue + `)(?:[^\s"',}]+)`), "${1}" + secretMark},
	{regexp.MustCompile(`(?i)\b(bearer|basic) [A-Za-z0-9+/=._-]{8,}`), "${1} " + secretMark},
}

// Note makes an error's text safe to save in our database and to log: what Postgres does not take in a text goes (a zero byte,
// half a letter), a login in an address goes, the object store's names go, it is one line, and it has an end.
func Note(text string) string {
	text = strings.ReplaceAll(strings.ToValidUTF8(text, "?"), "\x00", "")
	text = strings.Join(strings.Fields(text), " ")
	for _, step := range loginPatterns {
		text = step.pattern.ReplaceAllString(text, step.replace)
	}
	text = RedactObjectStore(text)
	if len(text) > noteLimit {
		text = strings.ToValidUTF8(text[:noteLimit], "") + "..."
	}
	return text
}
