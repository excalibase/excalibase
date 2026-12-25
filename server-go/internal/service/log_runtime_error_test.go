package service

import "testing"

const runtimeError = "unable to retrieve container logs for containerd://0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f"

// EXC-1070: what the container runtime says when a log is gone is not a line of the database's log.
func TestAContainerRuntimesErrorIsNotALogLine(t *testing.T) {
	symlinks := `failed to try resolving symlinks in path "/var/log/pods/a_b_c/postgres/0.log": lstat /var/log/pods/a_b_c: no such file or directory`
	line := "2026-01-01 00:00:00.000 UTC [1] LOG:  ready"
	for name, c := range map[string]struct{ raw, term, want string }{
		"nothing else":      {raw: runtimeError, want: logsGone + "\n"},
		"a missing file":    {raw: symlinks + "\n", want: logsGone + "\n"},
		"beside real lines": {raw: line + "\n" + runtimeError + "\n", want: line + "\n"},
		"a search":          {raw: runtimeError, term: "unable", want: ""},
		"a quoted one":      {raw: "LOG:  app said " + runtimeError, want: "LOG:  app said " + runtimeError},
		"no log at all":     {raw: "", want: ""},
	} {
		got := publicLogLines(c.raw, LogSearch{Term: c.term}, false)
		if got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
	}
}
