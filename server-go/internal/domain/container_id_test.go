package domain

import "testing"

func TestIsContainerID(t *testing.T) {
	cases := map[string]bool{
		"prj-aaaaaaaaaaaa":  true,
		"prj-a2b3c4d5e6f7":  true,
		"proj-aaaaaaaaaa":   false,
		"db-aaaaaaaaaaaa":   false,
		"prj-aaaaaaaaaaa":   false,
		"prj-aaaaaaaaaaaaa": false,
		"prj-AAAAAAAAAAAA":  false,
		"prj-aaaaaaaaaa1a":  false,
		"":                  false,
		"x/prj-aaaaaaaaaaa": false,
	}
	for id, want := range cases {
		if got := IsContainerID(id); got != want {
			t.Errorf("IsContainerID(%q) = %v, want %v", id, got, want)
		}
	}
}
