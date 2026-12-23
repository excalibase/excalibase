package tmpl

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"testing"
)

const probe = "Zq9-probe/value+42"

func TestErrors_NeverCarryValuesOrSource(t *testing.T) {
	sc := Scope{Secrets: map[string]string{"K": probe}, Inputs: map[string]any{"v": probe}}
	for _, src := range []string{
		"{{ int(secret('K')) }}", "{{ float(secret('K')) }}", "{{ fromJSON(secret('K')) }}", "{{ secret('K')[900] }}",
		"{{ date(secret('K')) }}", "{{ duration(inputs.v) }}", "{{ inputs.v.field.deeper }}", "{{ inputs.v + 1 }}",
		"{{ split(inputs.v, '-')[50] }}", "{{ inputs[inputs.v].x.y }}",
	} {
		_, err := newRenderer(sc).Value(src)
		if err == nil {
			continue
		}
		if strings.Contains(err.Error(), "Zq9") || strings.Contains(err.Error(), "probe") || strings.Contains(err.Error(), "{{") {
			t.Errorf("%s: %v", src, err)
		}
		if !strings.Contains(err.Error(), "expression 1") {
			t.Errorf("%s: no position: %v", src, err)
		}
	}
	for _, src := range []string{"{{ 'Zq9' +* }}", "{{ 'Zq9' + 1 }}", "{{ 'Zq9' ( }}"} {
		if err := Check(src); err == nil || strings.Contains(err.Error(), "Zq9") {
			t.Errorf("%s: %v", src, err)
		}
	}
}

func TestRender_RefusesFunctionValues(t *testing.T) {
	for _, src := range []string{
		"{{ now().Year }}", "x {{ now().Year }}", "{{ [now().Year] }}", "{{ {'a': now().Month} }}",
		"{{ string(now().Year) }}", "{{ toJSON(now().Year) }}",
	} {
		got, err := newRenderer(Scope{}).Value(src)
		if err == nil {
			t.Errorf("%s: %v", src, got)
		}
	}
}

func TestCheck_Limits(t *testing.T) {
	if err := Check(strings.Repeat("x", maxValueBytes+1)); !errors.Is(err, ErrTooLarge) {
		t.Errorf("size: %v", err)
	}
	if err := Check(strings.Repeat("{{ 1 }}", maxBlocks+1)); !errors.Is(err, ErrTooLarge) {
		t.Errorf("blocks: %v", err)
	}
	if err := Check(`{{ "a}}b" }}`); err == nil || !strings.Contains(err.Error(), "}} inside a string") {
		t.Errorf("hint: %v", err)
	}
}

func TestRender_BoundsOfTexts(t *testing.T) {
	half := Scope{Inputs: map[string]any{"s": strings.Repeat("y", 200<<10)}}
	if _, err := newRenderer(half).String("{{ inputs.s }}{{ inputs.s }}"); !errors.Is(err, ErrTooLarge) {
		t.Errorf("two blocks: %v", err)
	}
	for name, src := range map[string]string{"literal only": strings.Repeat("x", 250<<10), "blocks": strings.Repeat("x", 250<<10) + "{{ 1 }}"} {
		r := newRenderer(Scope{})
		var err error
		for range 6 {
			if _, err = r.String(src); err != nil {
				break
			}
		}
		if !errors.Is(err, ErrTooLarge) {
			t.Errorf("%s: %v", name, err)
		}
	}
	r := newRenderer(half)
	var err error
	for range 40 {
		if _, err = r.Value("{{ len(toJSON(inputs.s)) }}"); err != nil {
			break
		}
	}
	if !errors.Is(err, ErrTooLarge) {
		t.Errorf("built bytes are not counted: %v", err)
	}
}

func TestCheck_Patterns(t *testing.T) {
	for _, src := range []string{
		"{{ inputs.a matches inputs.b }}",
		"{{ filter(inputs.l, inputs.a matches 'x') }}",
		"{{ filter(inputs.l, inputs.a startsWith #) }}",
		"{{ filter(inputs.l, # endsWith inputs.a) }}",
	} {
		if Check(src) == nil {
			t.Errorf("%s accepted", src)
		}
	}
	for _, src := range []string{"{{ inputs.a matches '^x' }}", "{{ filter(inputs.l, # matches '^x') }}", "{{ any(inputs.l, # endsWith 'x') }}"} {
		if err := Check(src); err != nil {
			t.Errorf("%s: %v", src, err)
		}
	}
}

// Every way the probe secret is written must be hidden.
const encodedProbe = `pä ss/w<rd>&"1\` + "\n" + `second-line-of-the-value`

func noHTML(v string) string {
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	_ = e.Encode(v)
	return strings.Trim(strings.TrimSpace(b.String()), `"`)
}

func unicodeAll(v string, upper bool) string {
	var b strings.Builder
	for _, r := range v {
		h := fmt.Sprintf("%04x", r)
		if upper {
			h = strings.ToUpper(h)
		}
		b.WriteString(`\u` + h)
	}
	return b.String()
}

func percentAll(v, format string) string {
	var b strings.Builder
	for _, c := range []byte(v) {
		fmt.Fprintf(&b, format, c)
	}
	return b.String()
}

// lowerEscapes writes the two digits after each % in lower case.
func lowerEscapes(s string) string {
	for i := 0; i+2 < len(s); i++ {
		if s[i] == '%' {
			s = s[:i+1] + strings.ToLower(s[i+1:i+3]) + s[i+3:]
		}
	}
	return s
}

func encodingsOf(secret string) map[string]string {
	forms := map[string]string{
		"query": url.QueryEscape(secret), "path": url.PathEscape(secret),
		"query lower": lowerEscapes(url.QueryEscape(secret)), "path lower": lowerEscapes(url.PathEscape(secret)),
		"percent all": percentAll(secret, "%%%02X"), "percent all lower": percentAll(secret, "%%%02x"),
		"hex": hex.EncodeToString([]byte(secret)), "HEX": strings.ToUpper(hex.EncodeToString([]byte(secret))),
		"json no html": noHTML(secret), "json slash": strings.ReplaceAll(noHTML(secret), "/", `\/`),
		"json ascii": strings.Trim(strconv.QuoteToASCII(secret), `"`), "quoted": strings.Trim(strconv.Quote(secret), `"`),
		"unicode": unicodeAll(secret, false), "UNICODE": unicodeAll(secret, true),
		"crlf": strings.ReplaceAll(secret, "\n", "\r\n"), "one line": "second-line-of-the-value",
	}
	for _, prefix := range []string{"", "x:", "ab:", "user:", "admin@example:"} {
		for name, enc := range map[string]*base64.Encoding{"std": base64.StdEncoding, "url": base64.RawURLEncoding} {
			forms["base64 "+name+" "+prefix] = enc.EncodeToString([]byte(prefix + secret))
		}
	}
	return forms
}

func TestMasker_Encodings(t *testing.T) {
	m := NewMasker(map[string]string{"S": encodedProbe})
	for name, form := range encodingsOf(encodedProbe) {
		got := m.Mask("<" + form + ">")
		// Whatever is left may only come from the text around the secret.
		if !strings.Contains(got, "***") || len(got) > len("<***>")+24 {
			t.Errorf("%s: %q", name, got)
		}
	}
}

func TestMasker_WrappedBase64AndPEM(t *testing.T) {
	long := strings.Repeat("s3cret-value-", 10)
	enc := base64.StdEncoding.EncodeToString([]byte(long))
	for _, width := range []int{64, 76} {
		if got := NewMasker(map[string]string{"L": long}).Mask(wrapped(enc, width)); got != "***" {
			t.Errorf("width %d: %s", width, got)
		}
	}
	p := NewMasker(map[string]string{"K": "-----BEGIN KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQ\n-----END KEY-----"})
	header := "-----BEGIN KEY----- is a common header"
	if got := p.Mask(header); got != header {
		t.Errorf("header masked: %s", got)
	}
}

func TestMasker_OverlapsLeaveNoTail(t *testing.T) {
	m := NewMasker(map[string]string{"A": "abcdefgh", "B": "efghijkl", "C": "zzzzzzzz"})
	for in, want := range map[string]string{
		"<abcdefghijkl>": "<***>", "abcdefgh abcdefgh": "*** ***", "<zzzzzzzzzzz>": "<***>", "<abcdefghefghijkl>": "<***>",
	} {
		if got := m.Mask(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}

func TestMasker_KeysHoldingSecrets(t *testing.T) {
	m := NewMasker(map[string]string{"A": "s3cr3t-9", "W": "password"})
	for name, key := range map[string]string{
		"plain": "k_s3cr3t-9", "base64": base64.StdEncoding.EncodeToString([]byte("s3cr3t-9")),
		"hex": hex.EncodeToString([]byte("s3cr3t-9")),
	} {
		if _, err := m.Value(map[string]any{key: 1}); err == nil {
			t.Errorf("%s key accepted", name)
		}
	}
	if _, err := m.Value(map[string]any{"password": 1, "other": 2}); err != nil {
		t.Errorf("a common word as a key: %v", err)
	}
}

// The server parses expressions too, so one is kept short.
func TestCheck_ALongExpression(t *testing.T) {
	src := "{{ " + strings.Repeat("1+", maxExpressionBytes/2) + "1 }}"
	if err := Check(src); !errors.Is(err, ErrTooLarge) {
		t.Fatal(err)
	}
}

func TestMasker_AShortLineAloneIsNotMasked(t *testing.T) {
	m := NewMasker(map[string]string{"K": "short-line\nthis-line-is-long-enough"})
	if got := m.Mask("short-line / this-line-is-long-enough"); got != "short-line / ***" {
		t.Fatal(got)
	}
}

func TestRender_ChecksSizeBeforeItGoesOn(t *testing.T) {
	sc := Scope{Inputs: map[string]any{"s": strings.Repeat("y", 200<<10)}}
	// Over the bound after two blocks: the third is never evaluated.
	if _, err := newRenderer(sc).String("{{ inputs.s }}{{ inputs.s }}{{ secret('NOPE') }}"); !errors.Is(err, ErrTooLarge) {
		t.Errorf("string: %v", err)
	}
	// toJSON refuses a large value before writing it, whatever is done with the result.
	if _, err := newRenderer(sc).Value("{{ len(toJSON([inputs.s, inputs.s])) }}"); !errors.Is(err, ErrTooLarge) {
		t.Errorf("toJSON: %v", err)
	}
}

// Compiling in the server must never evaluate: folding constants would.
func TestCheck_DoesNotEvaluate(t *testing.T) {
	if err := Check("{{ 1 % 0 }}"); err != nil {
		t.Fatal(err)
	}
}

func TestMeasure_Depth(t *testing.T) {
	var deep any = 1
	for range maxValueDeep + 1 {
		deep = []any{deep}
	}
	if _, err := measure(deep); !errors.Is(err, ErrTooLarge) {
		t.Fatal(err)
	}
}

func TestMasker_EscapedSlashes(t *testing.T) {
	m := NewMasker(map[string]string{"K": "abc/def/ghij"})
	if got := m.Mask(`<abc\/def\/ghij>`); got != "<***>" {
		t.Fatal(got)
	}
}

func TestCheck_Patterns_AreSmall(t *testing.T) {
	for _, pattern := range []string{strings.Repeat("a", maxPatternBytes+1), "a{101}", "(a{2,500}){2}", "x{101,}", "["} {
		if Check("{{ inputs.a matches '"+pattern+"' }}") == nil {
			t.Errorf("%s accepted", pattern)
		}
	}
	if err := Check(`{{ inputs.a matches '^[a-z]{1,100}$' }}`); err != nil {
		t.Fatal(err)
	}
}

// What one definition may make the server compile is bounded.
func TestChecker_BudgetPerDefinition(t *testing.T) {
	c := NewChecker()
	for i := range maxDefinitionPatterns {
		if err := c.Check("{{ inputs.a matches 'x' }}"); err != nil {
			t.Fatal(i, err)
		}
	}
	if err := c.CheckCondition("{{ inputs.a matches 'x' }}"); !errors.Is(err, ErrTooLarge) {
		t.Errorf("patterns: %v", err)
	}
	c = NewChecker()
	hundred := strings.Repeat("{{ 1 }}", maxBlocks)
	for range maxDefinitionExpressions / maxBlocks {
		if err := c.Check(hundred); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.Check("{{ 1 }}"); !errors.Is(err, ErrTooLarge) {
		t.Errorf("expressions: %v", err)
	}
}
