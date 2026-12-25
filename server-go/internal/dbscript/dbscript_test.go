package dbscript

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/excalibase/provisioning-poc/internal/pgroles"
)

func answering(out string, err error, sent *string) Run {
	return func(_ context.Context, script string) (string, error) {
		if sent != nil {
			*sent = script
		}
		return out, err
	}
}

func TestAScriptThatReachesItsLastLineSucceedsWithoutTheMarkerInItsAnswer(t *testing.T) {
	var sent string
	out, err := Psql(context.Background(), "SELECT 1;\n", answering("1\n"+Done+"\n", nil, &sent))
	if err != nil || out != "1\n" {
		t.Fatalf("%q, %v", out, err)
	}
	if !strings.HasSuffix(sent, "SELECT 1;\n;\n\\echo "+Done+"\n") {
		t.Fatalf("sent %q", sent)
	}
	out, err = MySQL(context.Background(), "KILL 4;\n", answering(Done+"\n", nil, &sent))
	if err != nil || out != "" || !strings.HasSuffix(sent, "KILL 4;\nCOMMIT;\nSELECT '"+Done+"';\n") {
		t.Fatalf("%q, %v, sent %q", out, err, sent)
	}
}

// psql and mysql exit 0 on half a script: only the marker says it ran.
func TestNoMarkerIsNeverASuccess(t *testing.T) {
	for name, out := range map[string]string{"empty": "", "answer without the end": "1\n",
		"marker not last": Done + "\n1\n", "half a marker": Done[:len(Done)-2] + "\n"} {
		for dialect, run := range map[string]func(context.Context, string, Run) (string, error){"psql": Psql, "mysql": MySQL} {
			if _, err := run(context.Background(), "SELECT 1;", answering(out, nil, nil)); !errors.Is(err, ErrUnfinished) {
				t.Errorf("%s, %s: %v", dialect, name, err)
			}
		}
	}
}

func TestAFailedRunKeepsItsErrorAndOutput(t *testing.T) {
	broken := errors.New("exit status 3")
	out, err := Psql(context.Background(), "x", answering("ERROR: 55P03\n", broken, nil))
	if !errors.Is(err, broken) || out != "ERROR: 55P03\n" {
		t.Fatalf("%q, %v", out, err)
	}
}

// The k8s test double and the role scripts already print this one.
func TestTheMarkerIsTheRoleScriptsOwn(t *testing.T) {
	if Done != pgroles.RoleSQLDoneMarker {
		t.Fatal("two markers")
	}
}
