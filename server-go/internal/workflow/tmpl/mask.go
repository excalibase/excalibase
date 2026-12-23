package tmpl

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
)

const maskText = "***"

// Below this length, or when common, a value also occurs in ordinary text, and
// replacing it everywhere corrupts what a run passes between tasks. Such a
// value is masked only where it is the whole string.
const minMaskableLen = 8

// minLineLen is the shortest line of a multi-line value masked on its own:
// shorter ones are in plenty of other text.
const minLineLen = 16

var commonValues = set("password", "postgres", "changeme", "12345678", "123456789", "qwertyui", "username",
	"localhost", "password1", "administrator", "secret123", "letmein1", "mysql", "default", "testtest")

// Masker hides one project's secret values in what a run stores. It is made for
// one attempt and never changes, so no run sees another's secrets. A value the
// workflow changes first, by cutting or upper-casing it, is not recognised.
type Masker struct {
	values map[string]bool
	forms  []string // of the values that are replaced inside text
}

// NewMasker hides every value of secrets and the encoded forms it travels in.
func NewMasker(secrets map[string]string) *Masker {
	m := &Masker{values: make(map[string]bool, len(secrets))}
	for _, value := range secrets {
		if value != "" {
			m.values[value] = true
		}
	}
	m.forms = formsOf(m.values)
	return m
}

// Mask replaces every secret value in s with ***.
func (m *Masker) Mask(s string) string {
	if m.values[s] {
		return maskText
	}
	return replace(s, m.spans(s))
}

// spans marks every byte of s that belongs to an occurrence of a form, so that
// two secrets which overlap leave nothing of either.
func (m *Masker) spans(s string) []bool {
	var hidden []bool
	for _, form := range m.forms {
		done := 0 // marked up to here by this form
		for at := 0; ; {
			i := strings.Index(s[at:], form)
			if i < 0 {
				break
			}
			if hidden == nil {
				hidden = make([]bool, len(s))
			}
			start, end := at+i, at+i+len(form)
			for j := max(start, done); j < end; j++ {
				hidden[j] = true
			}
			done, at = end, start+1
		}
	}
	return hidden
}

func replace(s string, hidden []bool) string {
	if hidden == nil {
		return s
	}
	var out strings.Builder
	for i := range len(s) {
		switch {
		case !hidden[i]:
			out.WriteByte(s[i])
		case i == 0 || !hidden[i-1]:
			out.WriteString(maskText)
		}
	}
	return out.String()
}

// Value returns a copy of v with every secret masked in strings and numbers.
// Map keys are never rewritten, because tasks address outputs by them: a key
// that holds a long secret is an error, and so is a value that cannot be
// inspected. The caller must not store either.
func (m *Masker) Value(v any) (any, error) {
	if len(m.values) == 0 {
		return v, nil
	}
	switch val := v.(type) {
	case nil, bool:
		return val, nil
	case string:
		return m.Mask(val), nil
	case json.Number:
		return m.number(val.String(), val), nil
	case float64:
		return m.number(strconv.FormatFloat(val, 'f', -1, 64), val), nil
	case map[string]any:
		return m.object(val)
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			masked, err := m.Value(item)
			if err != nil {
				return nil, err
			}
			out[i] = masked
		}
		return out, nil
	}
	generic, err := toGeneric(v)
	if err != nil {
		return nil, err
	}
	return m.Value(generic)
}

func (m *Masker) object(val map[string]any) (any, error) {
	out := make(map[string]any, len(val))
	for key, item := range val {
		if m.keyHoldsSecret(key) {
			return nil, errors.New("an output's key holds a secret value")
		}
		masked, err := m.Value(item)
		if err != nil {
			return nil, err
		}
		out[key] = masked
	}
	return out, nil
}

// keyHoldsSecret reports a key with a secret, or a form of one, inside it. A
// short or common value is left alone: it is a normal word for a key.
func (m *Masker) keyHoldsSecret(key string) bool {
	return m.spans(key) != nil
}

// number hides a number only when it is a whole secret: a secret "1" must not
// erase every number containing the digit.
func (m *Masker) number(text string, original any) any {
	if m.values[text] {
		return maskText
	}
	return original
}

// toGeneric turns a typed value into maps, slices and json.Number, which keeps
// large integers exact.
func toGeneric(v any) (any, error) {
	encoded, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("inspect value for secrets: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	var out any
	if err := decoder.Decode(&out); err != nil {
		return nil, fmt.Errorf("inspect value for secrets: %w", err)
	}
	return out, nil
}

// formsOf lists what is looked for: each value long and rare enough to be
// replaced inside text, in the encodings it commonly travels in.
func formsOf(values map[string]bool) []string {
	var forms []string
	for v := range values {
		if len(v) >= minMaskableLen && !commonValues[strings.ToLower(v)] {
			forms = append(forms, encodedForms(v)...)
		}
	}
	slices.Sort(forms)
	forms = slices.Compact(forms)
	// An empty form would match everywhere.
	return slices.DeleteFunc(forms, func(f string) bool { return len(f) < minMaskableLen })
}

// base64Wrap is where the base64 tool (76) and PEM (64) break their lines.
var base64Wrap = []int{64, 76}

var percentEscape = regexp.MustCompile(`%[0-9A-F]{2}`)

func encodedForms(v string) []string {
	forms := []string{v}
	forms = append(forms, percentForms(v)...)
	forms = append(forms, base64Forms(v)...)
	forms = append(forms, hex.EncodeToString([]byte(v)), strings.ToUpper(hex.EncodeToString([]byte(v))))
	forms = append(forms, escapedForms(v)...)
	return append(forms, lineForms(v)...)
}

func percentForms(v string) []string {
	var upper, lower strings.Builder
	for _, c := range []byte(v) {
		fmt.Fprintf(&upper, "%%%02X", c)
		fmt.Fprintf(&lower, "%%%02x", c)
	}
	forms := []string{upper.String(), lower.String()}
	for _, form := range []string{url.QueryEscape(v), url.PathEscape(v)} {
		forms = append(forms, form, percentEscape.ReplaceAllStringFunc(form, strings.ToLower))
	}
	return forms
}

// base64Forms covers the value at any of the three places it can start in a
// longer text, such as user:secret. Only the characters that the value alone
// decides are kept, so what surrounds it does not matter.
func base64Forms(v string) []string {
	var forms []string
	for _, encoding := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
		for before := range 3 {
			whole := encoding.EncodeToString(append(make([]byte, before), v...))
			start, end := (8*before+5)/6, 8*(before+len(v))/6
			forms = append(forms, whole[start:end])
			if before > 0 {
				continue
			}
			// On its own the value also has its last, partial character and padding.
			padded := encoding.WithPadding(base64.StdPadding).EncodeToString([]byte(v))
			forms = append(forms, whole, padded)
			for _, width := range base64Wrap {
				forms = append(forms, wrapped(padded, width))
			}
		}
	}
	return forms
}

// escapedForms covers the value written inside a quoted string.
func escapedForms(v string) []string {
	var forms []string
	// JSON once and twice, by encoders that do and do not escape HTML.
	for _, inner := range []bool{true, false} {
		once := jsonEscaped(v, inner)
		forms = append(forms, once, jsonEscaped(once, true), jsonEscaped(once, false), strings.ReplaceAll(once, "/", `\/`))
	}
	quoted := strconv.Quote(v)
	ascii := strconv.QuoteToASCII(v)
	forms = append(forms, quoted[1:len(quoted)-1], ascii[1:len(ascii)-1])
	var lower, upper strings.Builder
	for _, unit := range utf16.Encode([]rune(v)) {
		fmt.Fprintf(&lower, `\u%04x`, unit)
		fmt.Fprintf(&upper, `\u%04X`, unit)
	}
	return append(forms, lower.String(), upper.String())
}

func wrapped(text string, width int) string {
	var out strings.Builder
	for len(text) > width {
		out.WriteString(text[:width])
		out.WriteByte('\n')
		text = text[width:]
	}
	out.WriteString(text)
	return out.String()
}

// lineForms covers a multi-line value, such as a PEM key, split or re-terminated.
// Short lines like its header are left out: they are in plenty of other text.
func lineForms(v string) []string {
	if !strings.Contains(v, "\n") {
		return nil
	}
	crlf := strings.ReplaceAll(strings.ReplaceAll(v, "\r\n", "\n"), "\n", "\r\n")
	forms := []string{crlf, jsonEscaped(crlf, false)}
	for line := range strings.SplitSeq(v, "\n") {
		line = strings.TrimSpace(line)
		if len(line) >= minLineLen && !strings.HasPrefix(line, "-----") {
			forms = append(forms, line)
		}
	}
	return forms
}

func jsonEscaped(v string, escapeHTML bool) string {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(escapeHTML)
	if err := encoder.Encode(v); err != nil {
		return v // a string always encodes; v itself is already a form
	}
	return strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(buf.String()), `"`), `"`)
}
