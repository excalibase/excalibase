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
	// original is a word as written, for MySQL names that keep their case.
	original string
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
		if unicode.IsSpace(src[at]) {
			at++
			continue
		}
		tok, err := nextToken(src, at, d)
		if err != nil {
			return nil, err
		}
		tokens = append(tokens, tok)
		at = tok.end
	}
	return tokens, nil
}

// nextToken reads the token that starts at at.
func nextToken(src []rune, at int, d Dialect) (token, error) {
	ch := src[at]
	switch {
	case isComment(src, at, d):
		return token{}, errComment
	case ch == '\'':
		end, err := quotedEnd(src, at, '\'', d == MySQL || escapeStringBefore(src, at))
		return stringOf(src, at, end, err)
	case ch == '"' && d == MySQL:
		// Without ANSI_QUOTES, which each batch's session pins, this is a string.
		end, err := quotedEnd(src, at, '"', true)
		return stringOf(src, at, end, err)
	case ch == '"' || ch == '`':
		return quotedName(src, at, ch)
	case ch == '$' && d == Postgres && dollarTag(src, at) != "":
		end, err := dollarEnd(src, at, dollarTag(src, at))
		return stringOf(src, at, end, err)
	case isWordRune(ch):
		end := at
		for end < len(src) && isWordRune(src[end]) {
			end++
		}
		word := string(src[at:end])
		return token{kind: wordToken, text: strings.ToLower(word), start: at, end: end, original: word}, nil
	}
	return token{kind: punctToken, text: string(ch), start: at, end: at + 1}, nil
}

func stringOf(src []rune, at, end int, err error) (token, error) {
	if err != nil {
		return token{}, err
	}
	return token{kind: stringToken, text: string(src[at:end]), start: at, end: end}, nil
}

func quotedName(src []rune, at int, quote rune) (token, error) {
	end, err := quotedEnd(src, at, quote, false)
	if err != nil {
		return token{}, err
	}
	name := strings.ReplaceAll(string(src[at+1:end-1]), string([]rune{quote, quote}), string(quote))
	return token{kind: nameToken, text: name, start: at, end: end}, nil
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
