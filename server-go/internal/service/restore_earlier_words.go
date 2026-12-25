package service

import "strings"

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
