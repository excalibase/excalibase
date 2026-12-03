package apidiff

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

type tokenKind int

const (
	tokenWord   tokenKind = iota // a bare word: keyword or unquoted name
	tokenQuoted                  // "name" or `name`
	tokenString                  // 'text', E'text' or $tag$text$tag$
	tokenPunct                   // one of ( ) , ; . [ ] and anything else
)

type token struct {
	kind tokenKind
	text string // as written; quotes removed from a quoted name
}

// keyword is the lower-cased bare word, or "" for anything else.
func (t token) keyword() string {
	if t.kind != tokenWord {
		return ""
	}
	return strings.ToLower(t.text)
}

func (t token) isPunct(p string) bool { return t.kind == tokenPunct && t.text == p }

// tokenize splits SQL into statements of tokens. Comments are dropped, and a
// string or quoted name is one token, so words inside them are never read as
// SQL. Postgres and MySQL differ in comment and string-escape rules.
func tokenize(sql string, d Dialect) [][]token {
	lex := lexer{src: sql, dialect: d}
	var statements [][]token
	var current []token
	for tok, ok := lex.next(); ok; tok, ok = lex.next() {
		if tok.isPunct(";") {
			statements, current = appendStatement(statements, current), nil
			continue
		}
		current = append(current, tok)
	}
	return appendStatement(statements, current)
}

func appendStatement(statements [][]token, statement []token) [][]token {
	if len(statement) == 0 {
		return statements
	}
	return append(statements, statement)
}

// lexer walks src by byte offset; every character it matches on is ASCII,
// so only the characters it keeps need decoding.
type lexer struct {
	src     string
	at      int
	dialect Dialect
}

func (l *lexer) peekIs(offset int, want byte) bool {
	return l.at+offset < len(l.src) && l.src[l.at+offset] == want
}

// runeAt is the character at offset from the cursor and its width in bytes.
func (l *lexer) runeAt(offset int) (rune, int) {
	return utf8.DecodeRuneInString(l.src[l.at+offset:])
}

func (l *lexer) next() (token, bool) {
	for l.at < len(l.src) {
		ch, width := l.runeAt(0)
		switch {
		case unicode.IsSpace(ch):
			l.at += width
		case l.dialect.MySQL && l.peekIs(0, '/') && l.peekIs(1, '*') && l.peekIs(2, '!'):
			l.at += 3
			return token{kind: tokenPunct, text: executableComment}, true
		case l.skipComment():
		case ch == '\'':
			return l.quotedString(l.dialect.MySQL), true
		case ch == '"' || ch == '`':
			return l.quotedName(l.src[l.at]), true
		case ch == '$' && l.dollarTag() != "":
			return l.dollarString(), true
		case isWordStart(ch):
			return l.word(), true
		default:
			l.at += width
			return token{kind: tokenPunct, text: l.src[l.at-width : l.at]}, true
		}
	}
	return token{}, false
}

// skipComment consumes one comment at the cursor and says whether there was one.
func (l *lexer) skipComment() bool {
	switch {
	case l.peekIs(0, '-') && l.peekIs(1, '-') && (!l.dialect.MySQL || l.commentGap(2)):
		l.skipLine()
	case l.dialect.MySQL && l.peekIs(0, '#'):
		l.skipLine()
	case l.peekIs(0, '/') && l.peekIs(1, '*'):
		l.skipBlock()
	default:
		return false
	}
	return true
}

// commentGap: MySQL starts a -- comment only when a space or control character follows.
func (l *lexer) commentGap(offset int) bool {
	if l.at+offset >= len(l.src) {
		return true
	}
	ch, _ := l.runeAt(offset)
	return unicode.IsSpace(ch) || unicode.IsControl(ch)
}

func (l *lexer) skipLine() {
	if end := strings.IndexByte(l.src[l.at:], '\n'); end >= 0 {
		l.at += end
		return
	}
	l.at = len(l.src)
}

// skipBlock consumes a /* */ comment; Postgres nests them, MySQL does not.
func (l *lexer) skipBlock() {
	depth := 0
	for l.at < len(l.src) {
		switch {
		case l.peekIs(0, '/') && l.peekIs(1, '*') && (depth == 0 || !l.dialect.MySQL):
			depth++
			l.at += 2
		case l.peekIs(0, '*') && l.peekIs(1, '/'):
			depth--
			l.at += 2
			if depth == 0 {
				return
			}
		default:
			l.at++
		}
	}
}

// quotedString reads 'text'; a doubled quote is one quote, and with
// backslashEscapes a backslash takes the next character literally.
func (l *lexer) quotedString(backslashEscapes bool) token {
	var text strings.Builder
	l.at++
	for l.at < len(l.src) {
		switch {
		case backslashEscapes && l.peekIs(0, '\\') && l.at+1 < len(l.src):
			ch, width := l.runeAt(1)
			text.WriteRune(ch)
			l.at += 1 + width
		case l.peekIs(0, '\'') && l.peekIs(1, '\''):
			text.WriteByte('\'')
			l.at += 2
		case l.peekIs(0, '\''):
			l.at++
			return token{kind: tokenString, text: text.String()}
		default:
			text.WriteByte(l.src[l.at])
			l.at++
		}
	}
	return token{kind: tokenString, text: text.String()}
}

func (l *lexer) quotedName(quote byte) token {
	var text strings.Builder
	l.at++
	for l.at < len(l.src) {
		if l.peekIs(0, quote) && l.peekIs(1, quote) {
			text.WriteByte(quote)
			l.at += 2
			continue
		}
		ch := l.src[l.at]
		l.at++
		if ch == quote {
			break
		}
		text.WriteByte(ch)
	}
	return token{kind: tokenQuoted, text: text.String()}
}

// dollarTag is the $tag$ that opens a dollar-quoted string at the cursor, or "".
func (l *lexer) dollarTag() string {
	end := l.at + 1
	for end < len(l.src) {
		ch, width := utf8.DecodeRuneInString(l.src[end:])
		if !unicode.IsLetter(ch) && !unicode.IsDigit(ch) && ch != '_' {
			break
		}
		end += width
	}
	if l.dialect.MySQL || end >= len(l.src) || l.src[end] != '$' {
		return ""
	}
	return l.src[l.at : end+1]
}

// dollarString reads $tag$text$tag$, searching for the closing tag in place.
func (l *lexer) dollarString() token {
	tag := l.dollarTag()
	l.at += len(tag)
	end := strings.Index(l.src[l.at:], tag)
	if end < 0 {
		text := l.src[l.at:]
		l.at = len(l.src)
		return token{kind: tokenString, text: text}
	}
	text := l.src[l.at : l.at+end]
	l.at += end + len(tag)
	return token{kind: tokenString, text: text}
}

func isWordStart(ch rune) bool { return unicode.IsLetter(ch) || ch == '_' || unicode.IsDigit(ch) }

func (l *lexer) word() token {
	start := l.at
	for l.at < len(l.src) {
		ch, width := l.runeAt(0)
		if !isWordStart(ch) && ch != '$' {
			break
		}
		l.at += width
	}
	text := l.src[start:l.at]
	if (text == "e" || text == "E") && l.peekIs(0, '\'') && !l.dialect.MySQL {
		return l.quotedString(true)
	}
	return token{kind: tokenWord, text: text}
}

// executableComment is MySQL's /*! ... */, which the server runs as code.
const executableComment = "/*!"
