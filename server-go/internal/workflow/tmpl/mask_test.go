package tmpl

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

const secretValue = `p@ss "word"/<1234567>`

func TestMasker_HidesEveryCommonForm(t *testing.T) {
	m := NewMasker(map[string]string{"A": secretValue})
	quoted, err := json.Marshal(secretValue)
	if err != nil {
		t.Fatal(err)
	}
	twice, err := json.Marshal(string(quoted))
	if err != nil {
		t.Fatal(err)
	}
	for name, form := range map[string]string{
		"plain": secretValue, "json": string(quoted), "json twice": string(twice),
		"base64": base64.StdEncoding.EncodeToString([]byte(secretValue)),
		"url":    url.QueryEscape(secretValue), "base64url": base64.RawURLEncoding.EncodeToString([]byte(secretValue)),
		"echo | base64": base64.StdEncoding.EncodeToString([]byte(secretValue + "\n")),
	} {
		got := m.Mask("before " + form + " after")
		if !strings.Contains(got, "***") || strings.Contains(got, strings.Trim(form, `"`)) {
			t.Errorf("%s leaked: %s", name, got)
		}
	}
}

func TestMasker_Values(t *testing.T) {
	m := NewMasker(map[string]string{"A": "long-secret-value-123456", "PIN": "4711", "W": "password"})
	got, err := m.Value(map[string]any{
		"a": []any{"x long-secret-value-123456", "4711", "order 4711", "password", "your password"},
		"n": float64(4711), "t": []string{"long-secret-value-123456"}, "ok": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := "map[a:[x *** *** order 4711 *** your password] n:*** ok:true t:[***]]"
	if fmt.Sprint(got) != want {
		t.Fatalf("got %v", got)
	}
	if _, err := m.Value(map[string]any{"k-long-secret-value-123456": 1}); err == nil {
		t.Error("a key holding a secret was accepted")
	}
	if _, err := m.Value(map[string]any{"f": func() {}}); err == nil {
		t.Error("a value that cannot be inspected was accepted")
	}
}

func TestMasker_LongestFirstAndMultiline(t *testing.T) {
	m := NewMasker(map[string]string{"A": "abcdefgh", "B": "abcdefgh-ijklmnop"})
	if got := m.Mask("x abcdefgh-ijklmnop y"); got != "x *** y" {
		t.Errorf("tail left: %s", got)
	}
	pem := "-----BEGIN KEY-----\nMIIEvQIBADANBgkqhkiG9w0BAQ\n-----END KEY-----"
	p := NewMasker(map[string]string{"K": pem})
	if got := p.Mask("line MIIEvQIBADANBgkqhkiG9w0BAQ end"); strings.Contains(got, "MIIE") {
		t.Errorf("line leaked: %s", got)
	}
	long := strings.Repeat("s3cret-value-", 10)
	wrapped := base64.StdEncoding.EncodeToString([]byte(long))
	if got := NewMasker(map[string]string{"L": long}).Mask(wrapped[:76] + "\n" + wrapped[76:152] + "\n" + wrapped[152:]); got != "***" {
		t.Errorf("wrapped base64: %s", got)
	}
}

func TestMasker_NoSecrets(t *testing.T) {
	m := NewMasker(nil)
	if got := m.Mask("abc"); got != "abc" {
		t.Error(got)
	}
	if v, err := m.Value(7); err != nil || v != 7 {
		t.Error(v, err)
	}
}
