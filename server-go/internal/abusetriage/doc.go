// Package abusetriage is the platform side of the abuse triage agent (EXC-756).
// A reader running on the owner's machine pulls open behaviour reviews, reads
// their metadata-only context, and posts one report per review. Nothing here
// suspends, throttles, stops, deletes or dismisses anything: the only write is
// the report, and it never changes a review's status.
package abusetriage
