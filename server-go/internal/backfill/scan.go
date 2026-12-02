package backfill

import (
	"errors"
	"strings"
	"unicode"
)

// Dialect is the SQL a statement is read as.
type Dialect int

const (
	Postgres Dialect = iota
	MySQL
)

type tokenKind int

const (
	wordToken tokenKind = iota
	nameToken
	stringToken
	punctToken
)

type token struct {
	kind       tokenKind
	text       string
	start, end int
}

func (t token) isPunct(p string) bool { return t.kind == punctToken && t.text == p }
func (t token) isWord(w string) bool  { return t.kind == wordToken && t.text == w }

var errComment = errors.New("comments are not allowed in a backfill statement")

// scan splits sql into tokens. Words are lower-cased, quoted names are
// unquoted, and any comment is refused so no fragment can hide the bounds
// the runner adds around it.
func scan(sql string, d Dialect) ([]token, error) {
	src := []rune(sql)
	var tokens []token
	for at := 0; at < len(src); {
		ch := src[at]
		switch {
		case unicode.IsSpace(ch):
			at++
		case isComment(src, at, d):
			return nil, errComment
		case ch == '\'':
			end, err := quotedEnd(src, at, '\'', d == MySQL || escapeStringBefore(src, at))
			if err != nil {
				return nil, err
			}
			tokens = append(tokens, token{stringToken, string(src[at:end]), at, end})
			at = end
		case ch == '"' || ch == '`':
			end, err := quotedEnd(src, at, ch, false)
			if err != nil {
				return nil, err
			}
			name := strings.ReplaceAll(string(src[at+1:end-1]), string([]rune{ch, ch}), string(ch))
			tokens = append(tokens, token{nameToken, name, at, end})
			at = end
		case ch == '$' && d == Postgres && dollarTag(src, at) != "":
			tag := dollarTag(src, at)
			end, err := dollarEnd(src, at, tag)
			if err != nil {
				return nil, err
			}
			tokens = append(tokens, token{stringToken, string(src[at:end]), at, end})
			at = end
		case isWordRune(ch):
			end := at
			for end < len(src) && isWordRune(src[end]) {
				end++
			}
			tokens = append(tokens, token{wordToken, strings.ToLower(string(src[at:end])), at, end})
			at = end
		default:
			tokens = append(tokens, token{punctToken, string(ch), at, at + 1})
			at++
		}
	}
	return tokens, nil
}

func isWordRune(ch rune) bool {
	return ch == '_' || ch == '$' || unicode.IsLetter(ch) || unicode.IsDigit(ch)
}

func isComment(src []rune, at int, d Dialect) bool {
	two := at+1 < len(src)
	switch {
	case src[at] == '-' && two && src[at+1] == '-':
		return true
	case src[at] == '/' && two && src[at+1] == '*':
		return true
	}
	return d == MySQL && src[at] == '#'
}

// escapeStringBefore is Postgres's E'...' form, where a backslash escapes.
func escapeStringBefore(src []rune, at int) bool {
	return at > 0 && (src[at-1] == 'e' || src[at-1] == 'E') && (at == 1 || !isWordRune(src[at-2]))
}

// quotedEnd is the index after the quote closing the one at start; a doubled
// quote is part of the text, and a backslash escapes when backslash is set.
func quotedEnd(src []rune, start int, quote rune, backslash bool) (int, error) {
	for at := start + 1; at < len(src); at++ {
		switch {
		case backslash && src[at] == '\\':
			at++
		case src[at] == quote && at+1 < len(src) && src[at+1] == quote:
			at++
		case src[at] == quote:
			return at + 1, nil
		}
	}
	return 0, errors.New("a quote is never closed")
}

// dollarTag is the $tag$ opening a Postgres dollar-quoted string at at, or "".
func dollarTag(src []rune, at int) string {
	for end := at + 1; end < len(src); end++ {
		switch {
		case src[end] == '$':
			return string(src[at : end+1])
		case !isWordRune(src[end]) || src[end] == '$':
			return ""
		}
	}
	return ""
}

func dollarEnd(src []rune, start int, tag string) (int, error) {
	rest := string(src[start+len(tag):])
	closing := strings.Index(rest, tag)
	if closing < 0 {
		return 0, errors.New("a dollar-quoted string is never closed")
	}
	return start + len(tag) + len([]rune(rest[:closing])) + len(tag), nil
}
