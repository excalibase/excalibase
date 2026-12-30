package domain

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestARefusalSaysOnlyItsOwnSentence(t *testing.T) {
	kind := errors.New("the disk is too large")
	refusal := Refuse(kind, "the plan allows up to %s", "1Gi")
	if refusal.Error() != "the disk is too large: the plan allows up to 1Gi" || !errors.Is(refusal, kind) {
		t.Errorf("%q", refusal)
	}
	var worded interface{ CustomerSentence() string }
	if !errors.As(fmt.Errorf("dial tcp 10.0.0.1: %w", refusal), &worded) || worded.CustomerSentence() != refusal.Error() {
		t.Errorf("%v", worded)
	}
	if said := Say("deploy again"); said.Error() != "deploy again" || !errors.Is(said, said) {
		t.Errorf("%q", said)
	}
}

// Somebody who hands a refusal another system's error must not put its words in front of a customer.
func TestARefusalGivenAnErrorLeavesItsWordsOut(t *testing.T) {
	got := Refuse(errors.New("invalid disk"), "size %v of %s", errors.New("dial tcp 10.0.0.1"), "data").Error()
	if strings.Contains(got, "10.0.0.1") || !strings.Contains(got, "data") {
		t.Errorf("%q", got)
	}
}
