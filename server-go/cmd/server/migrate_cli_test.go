package main

import (
	"errors"
	"testing"
)

// EXC-906: the pre-upgrade Job runs `migrate` and the release stops when it exits non-zero.
func TestMigrateExitCode(t *testing.T) {
	ok := func(string) error { return nil }
	failing := func(string) error { return errors.New("migration 130 failed") }
	cases := []struct {
		name string
		url  string
		run  func(string) error
		want int
	}{
		{"applied", "postgres://db", ok, 0},
		{"a migration fails", "postgres://db", failing, 1},
		{"no database configured", "", ok, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := migrateExitCode(c.url, c.run); got != c.want {
				t.Fatalf("exit code %d, want %d", got, c.want)
			}
		})
	}
}

func TestMigrateIsAListedCommand(t *testing.T) {
	if !commandListed("migrate") {
		t.Fatal("help must list the migrate command")
	}
}
