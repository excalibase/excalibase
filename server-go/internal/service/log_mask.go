package service

import (
	"regexp"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/logsafe"
)

// customerText takes out of a database's log text what a customer must not read in it: passwords, the platform's
// object store, and the platform's commands, files, hosts and instances. Every customer log line passes here.
func customerText(lines string) string {
	return logsafe.RedactObjectStore(hidePlatform(maskPasswords(lines)))
}

const passwordMark = "'***'"

var (
	passwordWord = regexp.MustCompile(`(?i)\b(?:pg|ssl)?password\b`)
	// uriPassword is the password of a connection URI, as in scheme://user:password@host.
	uriPassword = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://[^\s:/@'"]*:)[^\s/'"]+@`)
	dollarTag   = regexp.MustCompile(`^\$(?:[A-Za-z_][A-Za-z0-9_]*)?\$`)
)

// maskPasswords replaces the value after PASSWORD (CREATE and ALTER ROLE or USER, user mappings) and after
// password= (connection strings). A value it cannot read to its end is masked to the end of the entry.
func maskPasswords(text string) string {
	var sb strings.Builder
	for {
		found := passwordWord.FindStringIndex(text)
		if found == nil {
			break
		}
		sb.WriteString(text[:found[1]])
		text = text[found[1]:]
		entry := text[:entryEnd(text)]
		start, end, mark := passwordValue(entry)
		sb.WriteString(text[:start])
		sb.WriteString(mark)
		text = text[end:]
	}
	sb.WriteString(text)
	return uriPassword.ReplaceAllString(sb.String(), "${1}***@")
}

// entryEnd is where the log entry ends: PostgreSQL's stderr starts the further lines of one entry with a tab.
func entryEnd(text string) int {
	for i := 0; i < len(text); i++ {
		if text[i] == '\n' && (i+1 == len(text) || text[i+1] != '\t') {
			return i
		}
	}
	return len(text)
}

// passwordValue finds the value in what follows the word: entry[start:end] is replaced by mark.
func passwordValue(entry string) (start, end int, mark string) {
	i := skipBlank(entry, 0)
	if i < len(entry) && entry[i] == '=' {
		i = skipBlank(entry, i+1)
		if end, ok := literalEnd(entry[i:], true); ok {
			return i, i + end, passwordMark
		}
		word := strings.IndexAny(entry[i:], " \t\r\n")
		if word < 0 {
			word = len(entry) - i
		}
		if word == 0 {
			return 0, 0, ""
		}
		return i, i + word, "***"
	}
	if strings.HasPrefix(entry[i:], "--") {
		return i, len(entry), passwordMark
	}
	if end, ok := literalEnd(entry[i:], false); ok {
		return i, i + end, passwordMark
	}
	return 0, 0, ""
}

// skipBlank passes spaces, line breaks and block comments.
func skipBlank(s string, i int) int {
	for i < len(s) {
		switch {
		case strings.IndexByte(" \t\r\n", s[i]) >= 0:
			i++
		case strings.HasPrefix(s[i:], "/*"):
			closing := strings.Index(s[i+2:], "*/")
			if closing < 0 {
				return i
			}
			i += closing + 4
		default:
			return i
		}
	}
	return i
}

// literalEnd is the length of the SQL string literal s starts with, if it starts with one.
func literalEnd(s string, backslashes bool) (int, bool) {
	if tag := dollarTag.FindString(s); tag != "" {
		closing := strings.Index(s[len(tag):], tag)
		if closing < 0 {
			return len(s), true
		}
		return closing + 2*len(tag), true
	}
	open := 0
	switch {
	case strings.HasPrefix(s, "'"):
		open = 1
	case len(s) > 1 && strings.IndexByte("eE", s[0]) >= 0 && s[1] == '\'':
		open, backslashes = 2, true
	case len(s) > 1 && strings.IndexByte("nN", s[0]) >= 0 && s[1] == '\'':
		open = 2
	case len(s) > 2 && strings.IndexByte("uU", s[0]) >= 0 && s[1:3] == "&'":
		open = 3
	default:
		return 0, false
	}
	return quotedEnd(s, open, backslashes), true
}

// quotedEnd reads a quoted literal from i, with the parts SQL joins to it from the following lines. One that does
// not close, or closes into other text (a literal quoted inside another), takes all of s.
func quotedEnd(s string, i int, backslashes bool) int {
	for i < len(s) {
		switch {
		case backslashes && s[i] == '\\':
			i += 2
		case strings.HasPrefix(s[i:], "''"):
			i += 2
		case s[i] != '\'':
			i++
		default:
			next := skipBlank(s, i+1)
			if next < len(s) && s[next] == '\'' && strings.Contains(s[i+1:next], "\n") {
				i = next + 1
				continue
			}
			if i+1 < len(s) && strings.IndexByte(" \t\r\n;),\"", s[i+1]) < 0 {
				return len(s)
			}
			return i + 1
		}
	}
	return len(s)
}
