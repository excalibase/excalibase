package handler

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// EXC-946: the delete body may say whether the caller told the user this is the project's last database.
func TestDeleteBodyCarriesWhetherItIsTheLastDatabase(t *testing.T) {
	cases := map[string]*bool{
		``:                        nil,
		`{}`:                      nil,
		`{"lastDatabase": true}`:  ptr(true),
		`{"lastDatabase": false}`: ptr(false),
	}
	for body, want := range cases {
		opts, err := decodeDeprovisionOptions(httptest.NewRequest("DELETE", "/api/provision/proj-1", strings.NewReader(body)))
		if err != nil {
			t.Fatalf("%q: %v", body, err)
		}
		if (opts.ExpectLastDatabase == nil) != (want == nil) || (want != nil && *opts.ExpectLastDatabase != *want) {
			t.Errorf("%q: got %v, want %v", body, opts.ExpectLastDatabase, want)
		}
	}
}

func ptr(value bool) *bool { return &value }
