package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestRefuseUnknownCommandAnswersTheWordAndTheHelpWithStatus2(t *testing.T) {
	for _, word := range []string{"nonsense", "reset-pasword", "tenants status", "--version", "-x", ""} {
		var out bytes.Buffer
		if got := refuseUnknownCommand(word, &out); got != 2 {
			t.Errorf("%q: status %d, want 2", word, got)
		}
		text := out.String()
		if !strings.Contains(text, `unknown command "`+word+`"`) {
			t.Errorf("%q: the answer must name the word, got %q", word, text)
		}
		if !strings.Contains(text, "Usage: excalibase-provisioning") {
			t.Errorf("%q: the answer must carry the help text", word)
		}
	}
}
