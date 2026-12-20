package k8s

import (
	"errors"
	"testing"
)

// The mock primary answers with a clock and a position when a script asks, and keeps what the test gave.
func TestWithWALPosition(t *testing.T) {
	const both, position = "SELECT clock_timestamp(); SELECT pg_current_wal_lsn();", "SELECT pg_current_wal_lsn();"
	const clock = "2026-12-20T11:22:33.000000Z"
	for name, c := range map[string]struct {
		err              error
		stdin, out, want string
	}{
		"not asked":             {stdin: "SELECT 1;", out: "1\n", want: "1\n"},
		"the script failed":     {err: errors.New("refused"), stdin: both, out: "x", want: "x"},
		"position only":         {stdin: position, want: "0/16B3748\n"},
		"after other output":    {stdin: both, out: "2\n", want: "2\n" + mockClock + "\n0/16B3748\n"},
		"the test's position":   {stdin: both, out: "0/AB\n", want: mockClock + "\n0/AB\n"},
		"the test's clock":      {stdin: both, out: clock + "\n", want: clock + "\n0/16B3748\n"},
		"the test's whole mark": {stdin: both, out: "2\n" + clock + "\n0/AB\n", want: "2\n" + clock + "\n0/AB\n"},
	} {
		t.Run(name, func(t *testing.T) {
			if got := withWALPosition(c.err, c.stdin, c.out); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}
