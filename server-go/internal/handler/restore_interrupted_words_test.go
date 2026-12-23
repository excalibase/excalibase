package handler

import "testing"

// EXC-1171: the words that tell a customer how to get their data back after an
// interrupted in-place restore reach the customer.
func TestPublicFailureMessage_ShowsAnInterruptedInPlaceRestore(t *testing.T) {
	const sentence = "the restore replacing this project's database was interrupted; restore again from Backups — " +
		"the backup taken just before the restore holds the data as it was"
	if got := publicFailureMessage(sentence); got != sentence {
		t.Fatalf("message = %q", got)
	}
}
