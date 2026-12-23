// Package authz names what a caller does to a resource, so that access can be
// granted per action instead of per role.
package authz

import "strings"

// Action is one thing a caller does, written "<service>:<Verb>". The name is
// what a policy stores, so renaming one changes what stored policies mean.
type Action string

// The services whose actions never depend on a tenant.
const (
	// ServicePlatform holds the staff actions. They cannot be granted by a policy.
	ServicePlatform = "platform"
	// ServiceSelf holds what a caller does to their own account.
	ServiceSelf = "self"
	// ServiceCatalog holds reads of data that belongs to no tenant.
	ServiceCatalog = "catalog"
)

var services = map[string]bool{
	"org": true, "iam": true, "project": true, "database": true, "documentdb": true,
	"schema": true, "app": true, "site": true, "function": true, "storage": true,
	"workflow": true,
	"auth":     true, "monitoring": true, "backup": true, "billing": true,
	ServiceSelf: true, ServiceCatalog: true, ServicePlatform: true,
}

// Service is the part before the colon, or "" when the action is malformed.
func (a Action) Service() string {
	service, verb, found := strings.Cut(string(a), ":")
	if !found || !services[service] || !isVerb(verb) {
		return ""
	}
	return service
}

// isVerb reports whether verb is letters only and starts with a capital.
func isVerb(verb string) bool {
	if verb == "" || verb[0] < 'A' || verb[0] > 'Z' {
		return false
	}
	for _, letter := range verb {
		if (letter < 'A' || letter > 'Z') && (letter < 'a' || letter > 'z') {
			return false
		}
	}
	return true
}

// All is every action a policy may name or a staff route may demand.
func All() []Action {
	return append([]Action(nil), catalogue...)
}
