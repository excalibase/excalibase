package postgres

import (
	"errors"
	"strings"
	"testing"
)

const leakySecret = "s3cr3t-Passw0rd"

// EXC-906: a connect or parse error must never carry the database password into a log.
func TestOpenAndMigrateErrorsDoNotCarryThePassword(t *testing.T) {
	urls := map[string]string{
		"bad port":    "postgres://platform:" + leakySecret + "@127.0.0.1:notaport/platform?sslmode=disable",
		"unreachable": "postgres://platform:" + leakySecret + "@127.0.0.1:1/platform?sslmode=disable&connect_timeout=1",
		"bad escape":  "postgres://platform:" + leakySecret + "%zz@127.0.0.1:5432/platform",
		"keyword dsn": "host=127.0.0.1 port=1 user=platform password=" + leakySecret + " dbname=platform sslmode=disable connect_timeout=1",
	}
	for name, url := range urls {
		t.Run(name, func(t *testing.T) {
			if _, err := Open(url, 10, true); err == nil || strings.Contains(err.Error(), leakySecret) {
				t.Fatalf("Open: want an error without the password, got %v", err)
			}
			if err := Migrate(url); err == nil || strings.Contains(err.Error(), leakySecret) {
				t.Fatalf("Migrate: want an error without the password, got %v", err)
			}
		})
	}
}

func TestRedactDatabaseURL(t *testing.T) {
	cases := map[string]string{
		"postgres://u:" + leakySecret + "@h:5432/db?sslmode=disable": "postgres://u:***@h:5432/db?sslmode=disable",
		"postgres://u@h/db":                          "postgres://u@h/db",
		"postgres://h/db":                            "postgres://h/db",
		"host=h password=" + leakySecret + " user=u": "host=h password=*** user=u",
		"host=h password='a b' user=u":               "host=h password=*** user=u",
	}
	for in, want := range cases {
		if got := RedactDatabaseURL(in); got != want {
			t.Errorf("RedactDatabaseURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestScrubKeepsTheCauseAndHidesTheSecret(t *testing.T) {
	url := "postgres://u:" + leakySecret + "@h/db"
	cause := errors.New(`parse "` + url + `": invalid port`)
	err := scrubError(url, cause)
	if strings.Contains(err.Error(), leakySecret) || !strings.Contains(err.Error(), "invalid port") {
		t.Fatalf("got %q", err)
	}
	if !errors.Is(err, cause) {
		t.Fatal("the original error must stay reachable for errors.Is")
	}
	if scrubError(url, nil) != nil {
		t.Fatal("nil stays nil")
	}
}

func TestScrubHidesAPasswordQuotedOnItsOwn(t *testing.T) {
	err := scrubError("postgres://u:"+leakySecret+"@h/db", errors.New("auth for password "+leakySecret+" failed"))
	if strings.Contains(err.Error(), leakySecret) {
		t.Fatalf("got %q", err)
	}
	err = scrubError("postgres://u:p%40ss@h/db", errors.New("dial postgres://u:p%40ss@h/db failed, p@ss"))
	if strings.Contains(err.Error(), "p%40ss") || strings.Contains(err.Error(), "p@ss") {
		t.Fatalf("an encoded or decoded spelling leaked: %q", err)
	}
}
