package dbscript

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// sh exits 0 on half a script too, even with set -eu.
func TestAShellScriptHasSucceededOnlyWhenItsLastLineRan(t *testing.T) {
	var sent string
	out, err := Shell(context.Background(), "set -eu\ntrue\n", answering("x\n"+Done+"\n", nil, &sent))
	if err != nil || out != "x\n" || !strings.HasSuffix(sent, "true\necho "+Done+"\n") {
		t.Fatalf("%q, %v, sent %q", out, err, sent)
	}
	if _, err := Shell(context.Background(), "set -eu\ntrue\n", answering("x\n", nil, nil)); !errors.Is(err, ErrUnfinished) {
		t.Fatalf("%v", err)
	}
}
