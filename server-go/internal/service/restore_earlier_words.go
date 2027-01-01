package service

import (
	"errors"
	"strings"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// EXC-1286: what a project page says of one restore must not read, in a later answer, as said of the later one.

// earlierWords turns a stopped project's sentence, written about its own try, into one read after a later one.
var earlierWords = strings.NewReplacer(
	"this restore has not succeeded", "an earlier restore did not succeed",
	"the restore did not complete", "an earlier restore did not complete",
	"before this try", "before a later try",
)

func ofAnEarlierRestore(way string) string {
	said := earlierWords.Replace(way)
	if said == "" {
		return ""
	}
	return strings.ToUpper(said[:1]) + said[1:]
}

// RestoreUncopiedBefore is how RestoreUncopied read before EXC-1532; rows written then still hold it.
const RestoreUncopiedBefore = "the database could not be copied before replacing it, so nothing was changed; our team has been told"

// ownWords says of this try alone what a refusal says of the database: an earlier restore may have removed the old one.
var ownWords = strings.NewReplacer(
	"The restore did not start. Nothing was changed", "The restore did not start. This try changed nothing",
	"nothing was changed", "this try changed nothing",
)

// changedNothingItself is the answer of a restore of a project that stood at status, where an earlier one may have left it
// stopped (EXC-1532).
func changedNothingItself(status string, err error) error {
	var outcome *InPlaceRestoreError
	if status == string(domain.StatusActive) || !errors.As(err, &outcome) {
		return err
	}
	return &InPlaceRestoreError{Public: ownWords.Replace(outcome.Public), Cause: outcome.Cause}
}
