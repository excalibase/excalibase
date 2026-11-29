package postgres

import (
	"net/url"
	"regexp"
	"strings"
)

// keywordPassword matches password=value or password='quoted value' in a keyword/value DSN.
var keywordPassword = regexp.MustCompile(`(?i)(\bpassword\s*=\s*)('(?:[^'\\]|\\.)*'|\S+)`)

const redacted = "***"

// RedactDatabaseURL hides the password in a connection string, in URL form
// (postgres://user:password@host/db) and in keyword form (password=...), so the
// string can be logged.
func RedactDatabaseURL(raw string) string {
	raw = keywordPassword.ReplaceAllString(raw, "${1}"+redacted)
	scheme := strings.Index(raw, "://")
	if scheme < 0 {
		return raw
	}
	rest := raw[scheme+3:]
	search := rest
	if cut := strings.IndexAny(rest, "?#"); cut >= 0 {
		search = rest[:cut]
	}
	at := strings.LastIndex(search, "@")
	if at < 0 {
		return raw
	}
	user, _, hasPassword := strings.Cut(rest[:at], ":")
	if !hasPassword {
		return raw
	}
	return raw[:scheme+3] + user + ":" + redacted + rest[at:]
}

// passwordsIn lists the spellings of the password a connection string carries.
func passwordsIn(raw string) []string {
	found := parsedURLPassword(raw)
	if RedactDatabaseURL(raw) == raw {
		return found
	}
	// Whatever the redaction removed, in the raw spelling too.
	found = append(found, rawURLPassword(raw)...)
	for _, match := range keywordPassword.FindAllStringSubmatch(raw, -1) {
		found = append(found, strings.Trim(match[2], "'"))
	}
	return found
}

func parsedURLPassword(raw string) []string {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.User == nil {
		return nil
	}
	if password, ok := parsed.User.Password(); ok && password != "" {
		return []string{password}
	}
	return nil
}

func rawURLPassword(raw string) []string {
	scheme := strings.Index(raw, "://")
	if scheme < 0 {
		return nil
	}
	rest := raw[scheme+3:]
	at := strings.LastIndex(rest, "@")
	if at < 0 {
		return nil
	}
	if _, password, ok := strings.Cut(rest[:at], ":"); ok && password != "" {
		return []string{password}
	}
	return nil
}

type redactedError struct {
	message string
	cause   error
}

func (e *redactedError) Error() string { return e.message }
func (e *redactedError) Unwrap() error { return e.cause }

// scrubError returns err with the connection string's password removed from its
// text. Driver and URL-parsing errors can quote the whole string. The original
// error stays reachable through errors.Is and errors.As.
func scrubError(databaseURL string, err error) error {
	if err == nil {
		return nil
	}
	message := err.Error()
	for _, password := range passwordsIn(databaseURL) {
		message = strings.ReplaceAll(message, password, redacted)
	}
	return &redactedError{message: message, cause: err}
}
