package mcpserver

import (
	"regexp"
	"strings"
)

var escapedInQuotes = regexp.MustCompile(`\\(.)`)

// holdsWriteBack reports whether a Prefer header asks for a trial (tx=rollback) or capped (max-affected) write, or
// holds one of the two written so it cannot be read. It reads the header as the engine's REST API does: split at
// commas and semicolons, names in any case, values as written, and a quote that opens a value keeps both inside it.
func holdsWriteBack(line string) bool {
	start, held := 0, false
	quoted, valueStarts, inValue, parameter := false, false, false, false
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case quoted && c == '\\':
			i++
		case quoted:
			quoted = c != '"'
		case c == ',' || c == ';':
			held = preferenceHolds(line[start:i], parameter) || held
			start, parameter = i+1, c == ';'
			valueStarts, inValue = false, false
		default:
			quoted = valueStarts && c == '"'
			valueStarts = (c == '=' && !inValue) || (valueStarts && (c == ' ' || c == '\t'))
			inValue = inValue || c == '='
		}
	}
	return preferenceHolds(line[start:], parameter) || held || quoted
}

// preferenceHolds reads one part of the line; a parameter follows a semicolon and is not a preference of its own.
func preferenceHolds(part string, parameter bool) bool {
	name, raw, _ := strings.Cut(part, "=")
	name, raw = strings.ToLower(strings.TrimSpace(name)), strings.TrimSpace(raw)
	buried := holdingWord(strings.TrimSpace(strings.NewReplacer(`"`, "", "'", "").Replace(name)))
	if space := strings.IndexAny(raw, " \t"); buried == "" && space >= 0 && !strings.HasPrefix(raw, `"`) {
		// A forgotten comma leaves the next preference inside this value.
		buried = holdingWord(strings.ToLower(raw[space:]))
	}
	if buried != "" && (parameter || buried != name) {
		return true
	}
	if parameter {
		return false
	}
	if len(raw) >= 2 && strings.HasPrefix(raw, `"`) && strings.HasSuffix(raw, `"`) {
		raw = escapedInQuotes.ReplaceAllString(raw[1:len(raw)-1], "$1")
	}
	return (name == "tx" && raw != "commit") || (name == "max-affected" && raw != "")
}

// holdingWord is tx or max-affected when one of them is a word of text, up to its "="; else empty.
func holdingWord(text string) string {
	for _, word := range strings.Fields(text) {
		if name, _, _ := strings.Cut(word, "="); name == "tx" || name == "max-affected" {
			return name
		}
	}
	return ""
}
