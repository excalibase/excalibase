package domain

import (
	"fmt"
	"slices"
)

// Refusal is a refusal with the sentence its own code wrote for the customer (EXC-1386). A customer is shown
// CustomerSentence and nothing else: what an error is wrapped in or joined to stays in the log.
type Refusal struct {
	kind     error
	sentence string
}

// Refuse words a refusal of a kind: the kind's sentence, then the detail. The arguments are the customer's own
// names and figures; an error among them is left out, since its words were not written for the customer.
func Refuse(kind error, format string, args ...any) error {
	args = slices.Clone(args)
	for i, arg := range args {
		if _, raw := arg.(error); raw {
			args[i] = "(see the log)"
		}
	}
	return &Refusal{kind: kind, sentence: kind.Error() + ": " + fmt.Sprintf(format, args...)}
}

// Say is a refusal that is its own kind: one sentence, written for the customer.
func Say(sentence string) error { return &Refusal{sentence: sentence} }

func (r *Refusal) Error() string { return r.sentence }

func (r *Refusal) Unwrap() error { return r.kind }

// CustomerSentence is what the customer reads of this refusal.
func (r *Refusal) CustomerSentence() string { return r.sentence }
