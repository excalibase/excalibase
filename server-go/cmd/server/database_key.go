package main

import (
	"context"
	"log"
	"time"

	"github.com/excalibase/provisioning-poc/internal/dbid"
)

// warmDeadline bounds the read of known database ids at start.
const warmDeadline = 5 * time.Second

// databaseKeyResolver resolves db- ids to internal keys from the alias table, and
// drops what it cached whenever a database is created or deleted. A store without
// the table (a test double) yields nil: db- ids then simply do not resolve. A store
// that can list its ids fills the cache before the first request; a failed list
// starts empty.
func databaseKeyResolver(stores any) *dbid.Resolver {
	lookup, ok := stores.(dbid.Lookup)
	if !ok {
		return nil
	}
	resolver := dbid.NewResolver(lookup, dbid.Options{})
	if listener, ok := stores.(interface{ SetAliasListener(func(string)) }); ok {
		listener.SetAliasListener(resolver.InvalidateKey)
	}
	if lister, ok := stores.(interface {
		DatabaseAliases(ctx context.Context, limit int) ([]dbid.Alias, error)
	}); ok {
		ctx, cancel := context.WithTimeout(context.Background(), warmDeadline)
		if err := resolver.Warm(ctx, lister.DatabaseAliases); err != nil {
			log.Printf("WARN: read known database ids at start: %v", err)
		}
		cancel()
	}
	return resolver
}
