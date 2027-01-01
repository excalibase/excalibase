package logsafe

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestANoteCarriesNoLogin(t *testing.T) {
	pass := strings.Repeat("zx", 8)
	for _, text := range []string{
		`dial postgres://app:` + pass + `@db.internal:5432/x: refused`,
		`dial "postgres://app:` + pass + `/a@b@db.internal:5432/x?sslmode=require": refused`,
		`root:` + pass + `@tcp(db.internal:3306)/x refused`,
		`host=db.internal user=app password=` + pass + ` refused`,
		`{"token": "` + pass + `", "host": "db.internal"}`,
		`PGPASSWORD=` + pass + ` psql -h db.internal`,
		`GET https://db.internal/backups/p?X-Signature=` + pass + `&X-Expires=9: 403`,
		`Authorization: Bearer ` + pass + ` db.internal`,
	} {
		if got := Note(text); strings.Contains(got, pass) || !strings.Contains(got, "db.internal") {
			t.Errorf("%q became %q", text, got)
		}
	}
	for _, plain := range []string{`password authentication failed for user "app"`, "http://10.0.0.1:8080/x did not answer", "no token was found"} {
		if got := Note(plain); got != plain {
			t.Errorf("%q became %q", plain, got)
		}
	}
}

func TestANoteCanAlwaysBeSaved(t *testing.T) {
	for name, text := range map[string]string{
		"zero byte": "a\x00b", "half a letter": "caf\xc3", "long": strings.Repeat("é", 4000), "lines": "one\r\n\ttwo",
		"cut in a letter": "x" + strings.Repeat("é", 4000), "nothing": "",
	} {
		got := Note(text)
		if !utf8.ValidString(got) || strings.ContainsAny(got, "\x00\r\n") || len(got) > noteLimit+3 {
			t.Errorf("%s: %q", name, got)
		}
	}
	if got := Note("one\r\n\ttwo"); got != "one two" {
		t.Errorf("%q", got)
	}
}
