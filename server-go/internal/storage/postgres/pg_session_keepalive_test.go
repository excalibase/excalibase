package postgres

import (
	"net/url"
	"strings"
	"testing"
)

func TestWithSessionKeepalives_URLForm(t *testing.T) {
	got := withSessionKeepalives("postgres://platform:pw@db:5432/platform?sslmode=disable")
	u, err := url.Parse(got)
	if err != nil {
		t.Fatal(err)
	}
	if u.Query().Get("sslmode") != "disable" {
		t.Errorf("sslmode lost: %s", got)
	}
	if opts := u.Query().Get("options"); opts != keepaliveOptions {
		t.Errorf("options = %q, want %q", opts, keepaliveOptions)
	}
}

func TestWithSessionKeepalives_URLFormKeepsExistingOptions(t *testing.T) {
	got := withSessionKeepalives("postgresql://platform:pw@db/platform?options=-c%20statement_timeout%3D5000")
	u, err := url.Parse(got)
	if err != nil {
		t.Fatal(err)
	}
	opts := u.Query().Get("options")
	if !strings.Contains(opts, "statement_timeout=5000") || !strings.Contains(opts, keepaliveOptions) {
		t.Errorf("options = %q, want both the existing and the keepalive settings", opts)
	}
}

func TestWithSessionKeepalives_KeyValueForm(t *testing.T) {
	got := withSessionKeepalives("host=db user=platform dbname=platform sslmode=disable")
	if !strings.Contains(got, "options='"+keepaliveOptions+"'") || !strings.HasPrefix(got, "host=db user=platform") {
		t.Errorf("got %q", got)
	}
}

func TestWithSessionKeepalives_KeyValueFormWithOptionsIsLeftAlone(t *testing.T) {
	// The driver keeps the last of a repeated key, so adding ours would drop theirs.
	in := "host=db options='-c statement_timeout=5000'"
	if got := withSessionKeepalives(in); got != in {
		t.Errorf("got %q", got)
	}
}

func TestWithSessionKeepalives_UnparseableIsReturnedUnchanged(t *testing.T) {
	in := "postgres://%zz"
	if got := withSessionKeepalives(in); got != in {
		t.Errorf("got %q, want the input back so the driver reports its own error", got)
	}
}
