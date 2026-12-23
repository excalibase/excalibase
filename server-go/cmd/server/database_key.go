package main

import "github.com/excalibase/provisioning-poc/internal/dbid"

// databaseKeyResolver resolves db- ids to internal keys from the alias table, and
// drops what it cached whenever a database is created or deleted. A store without
// the table (a test double) yields nil: db- ids then simply do not resolve.
func databaseKeyResolver(stores any) *dbid.Resolver {
	lookup, ok := stores.(dbid.Lookup)
	if !ok {
		return nil
	}
	resolver := dbid.NewResolver(lookup, dbid.Options{})
	if listener, ok := stores.(interface{ SetAliasListener(func(string)) }); ok {
		listener.SetAliasListener(resolver.InvalidateKey)
	}
	return resolver
}
