package schema

import (
	"regexp"
	"strings"
)

// notOwner is Postgres' refusal of a change only the object's owner may make,
// for the kinds a customer can make over either login.
var notOwner = regexp.MustCompile(`must be owner of (?:table|view|materialized view|foreign table|sequence|index|function|procedure|type|schema|relation) (\S+)`)

// Who does own it is not in the message: the customer's own login, or another.
const notOwnerHint = ". Studio's database login does not own it, so Studio cannot change it. " +
	"If you made it over your own database connection (Connect tab), run this change there."

// ExplainNotOwner adds why, and the way out, to a "must be owner of" message
// (EXC-1334). Studio runs as the platform's login. The platform's schemas are
// not the customer's.
func ExplainNotOwner(message string) string {
	found := notOwner.FindStringSubmatch(message)
	if found == nil || strings.HasPrefix(found[1], "excalibase") || found[1] == "auth" {
		return message
	}
	return message + notOwnerHint
}
