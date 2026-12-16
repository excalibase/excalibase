package main

import "strings"

// matrixRequestPath is the path the route matrix drives a row with. The bootstrap token manages named service
// principals only, so the row that lists one principal's tokens is driven with a name the token holds.
func matrixRequestPath(pattern string) string {
	named := strings.ReplaceAll(pattern, "/api/admin/service-accounts/{name}/", "/api/admin/service-accounts/svc-auth/")
	return concreteRequestPath(named)
}
