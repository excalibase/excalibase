// Package decision answers, for one request that reached a route, whether the
// caller may make it: the order the route table states, from the credential's
// own limits, through whether the caller is in the org that owns the resource,
// to the policies attached to them.
//
// Decide is pure. The resource a request names is resolved from the database
// by Resolve, and the caller's attachments are read by iam.LoadGrants; neither
// reads anything the caller sent for an org, and an id that does not resolve is
// a deny, never a guess. Only the shadow check (internal/iam/shadow) calls it, after a request has been answered.
package decision
