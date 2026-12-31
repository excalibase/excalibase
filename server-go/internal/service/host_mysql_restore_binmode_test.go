package service

import "testing"

// The single-host restore client uses the same options as the cluster's
// restore, so text comes back unchanged.
func TestHostMySQLLoadScript_MatchesClusterReplayClientOptions(t *testing.T) {
	cases := map[string]hostMySQLLoad{
		"dump only": {stopAt: ""},
		"to a point in time": {
			stopAt:  "2026-01-01 00:00:00",
			binlogs: []S3Object{{Key: "p/" + binlogBase + "000001.gz", SizeBytes: 1}},
		},
	}
	for name, load := range cases {
		t.Run(name, func(t *testing.T) {
			script := hostMySQLLoadScript(load)
			if !hasClientFlag(script, "--binary-mode") {
				t.Fatalf("single-host restore client options differ from the cluster restore: %q", script)
			}
		})
	}
}

func hasClientFlag(script, flag string) bool {
	want := "mysql " + flag + " "
	for i := 0; i+len(want) <= len(script); i++ {
		if script[i:i+len(want)] == want {
			return true
		}
	}
	return false
}
