package docperm

import (
	"fmt"
	"math/big"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
)

const (
	claimOpen  = "{{"
	claimClose = "}}"

	maxLikeSegments = 8
	maxLikeLength   = 512
)

// number is a JSON number token. The engine reads a whole-number token as a
// Long (or a BigDecimal of its digits) and any other token as a double turned
// into a BigDecimal, which prints a decimal point (5.0). Its parseInt and
// parseLong do not read that, so only a whole-number token can be an int or a
// long. A decimal point or exponent that the engine would still read (1e10) is
// refused here as well: the platform is stricter, never looser.
type number struct {
	integral bool
	text     string
}

var integerToken = regexp.MustCompile(`^-?[0-9]+$`)

func parseNumber(token string) number {
	return number{integral: integerToken.MatchString(token), text: token}
}

// scalarText is PermissionTranslator.scalar: the literal as text, only when its
// JSON type is the one the field declares.
func scalarText(kind string, literal any) (string, error) {
	text, err := fitText(kind, literal)
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(text, claimOpen) && strings.HasSuffix(text, claimClose) {
		return "", fmt.Errorf("the value looks like a claim ({{...}}); use a session variable")
	}
	return text, nil
}

func fitText(kind string, literal any) (string, error) {
	switch typed := literal.(type) {
	case nil:
		return "", fmt.Errorf("a null literal never matches: use _is_null")
	case string:
		if kind == kindString || kind == kindObjectID || kind == kindDatetime {
			return typed, nil
		}
	case bool:
		if kind == kindBoolean {
			return fmt.Sprint(typed), nil
		}
	case number:
		if kind == kindDouble || (typed.integral && (kind == kindInt || kind == kindLong)) {
			return typed.text, nil
		}
	}
	return "", fmt.Errorf("the value is not a %s, which is how the field is declared", kind)
}

// validForKind is RowSecurity.checkLiteral: resolve the text as the kind's
// rule type, then turn it into the BSON scalar the field stores.
func validForKind(kind, text string) bool {
	switch kind {
	case kindObjectID:
		return objectIDPattern.MatchString(text)
	case kindInt:
		return parsesAsInteger(text, 32)
	case kindLong:
		return parsesAsInteger(text, 64)
	case kindDatetime:
		return parsesAsTimestamp(text)
	}
	return true
}

var objectIDPattern = regexp.MustCompile(`^[0-9a-fA-F]{24}$`)

func parsesAsInteger(text string, bits uint) bool {
	value, ok := new(big.Int).SetString(text, 10)
	if !ok || strings.ContainsAny(text, "_ ") || strings.HasPrefix(text, "0x") {
		return false
	}
	limit := new(big.Int).Lsh(big.NewInt(1), bits-1)
	return value.Cmp(new(big.Int).Neg(limit)) >= 0 && value.Cmp(limit) < 0
}

// timestampForm is an ISO-8601 date and time, with seconds and a zone (what
// Instant.parse reads) or without a zone, seconds optional (what
// LocalDateTime.parse reads).
var timestampForm = regexp.MustCompile(`^(\d{4})-(\d{2})-(\d{2})T(\d{2}):(\d{2})(?::(\d{2})(?:\.\d{1,9})?)?(Z|[+-](\d{2}):(\d{2}))?$`)

// parsesAsTimestamp is Instant.parse, then LocalDateTime.parse.
func parsesAsTimestamp(text string) bool {
	parts := timestampForm.FindStringSubmatch(text)
	if parts == nil {
		return false
	}
	if parts[7] != "" && (parts[6] == "" || !offsetInRange(parts[8], parts[9])) {
		return false
	}
	var field [6]int
	for index := range field {
		field[index], _ = strconv.Atoi(parts[index+1])
	}
	year, month, day, hour, minute, second := field[0], field[1], field[2], field[3], field[4], field[5]
	moment := time.Date(year, time.Month(month), day, hour, minute, second, 0, time.UTC)
	return moment.Year() == year && int(moment.Month()) == month && moment.Day() == day &&
		hour < 24 && minute < 60 && second < 60
}

// offsetInRange is ZoneOffset's range: up to 18:00 either way, minutes below 60.
func offsetInRange(hours, minutes string) bool {
	h, _ := strconv.Atoi(hours)
	m, _ := strconv.Atoi(minutes)
	return m < 60 && (h < 18 || (h == 18 && m == 0))
}

// likeUsable is Predicates.likeToRegex returning something: a pattern ending in
// an escape, with too many segments or too long, cannot be matched safely.
func likeUsable(pattern string) bool {
	segments, escapedEnd := 1, false
	runes := []rune(pattern)
	units := len(utf16.Encode(runes))
	for at := 0; at < len(runes); at++ {
		switch runes[at] {
		case '\\':
			if at+1 == len(runes) {
				escapedEnd = true
			}
			at++
		case '%':
			segments++
			for at+1 < len(runes) && runes[at+1] == '%' {
				at++
			}
		}
	}
	return !escapedEnd && segments <= maxLikeSegments+1 && units <= maxLikeLength
}

func isClaim(text string) bool {
	return strings.HasPrefix(text, claimOpen) && strings.HasSuffix(text, claimClose)
}

// paddedOrEmpty is String.strip() changing the text, or it being empty. Java's
// strip also trims the control separators U+001C to U+001F, which unicode.IsSpace
// leaves alone.
func paddedOrEmpty(text string) bool {
	return text == "" || strings.TrimFunc(text, func(r rune) bool { return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f) }) != text
}
