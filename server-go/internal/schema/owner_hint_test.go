package schema

import (
	"strings"
	"testing"
)

func TestExplainNotOwner(t *testing.T) {
	for _, message := range []string{
		"must be owner of table books",
		"pq: must be owner of view v (42501)",
		"must be owner of materialized view m",
		"must be owner of relation books",
		"must be owner of type mood",
	} {
		got := ExplainNotOwner(message)
		// Whose it is is not known here: it may be postgres's, or a third role's.
		if !strings.HasPrefix(got, message) || !strings.Contains(got, "does not own it") ||
			strings.Contains(got, "your own login owns it") || strings.Contains(got, "It was made over") ||
			!strings.Contains(got, "over your own database connection") || strings.Contains(got, "excalibase_app") {
			t.Errorf("%q became %q", message, got)
		}
	}
	// What the platform owns is not the customer's own login's.
	for _, message := range []string{
		"must be owner of publication cdc_watcher_pub",
		"must be owner of extension vector",
		"must be owner of schema excalibase",
		"permission denied for table books",
		"",
	} {
		if got := ExplainNotOwner(message); got != message {
			t.Errorf("%q became %q", message, got)
		}
	}
}
