// Package iam decides whether a set of attached policies allows an action on a
// resource. It is pure: no database, no HTTP, no clock. A caller reads the
// attachments, hands them in as Grants and gets a Decision back.
//
// The rule is fixed: an explicit deny in any attached policy wins; otherwise
// an allow is needed; otherwise the answer is deny. Anything malformed, unknown
// or nil is a deny, and nothing here panics on input.
package iam
