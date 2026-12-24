package k8s

import "context"

type newDatabaseKey struct{}

// ForNewDatabase marks a context as building a database that did not exist before. Only such a build is
// refused for the servers' room when its cluster is written: a database that is put back (a restore over
// itself, its undo, any remake of its cluster) is never refused after its old cluster is gone.
func ForNewDatabase(ctx context.Context) context.Context {
	return context.WithValue(ctx, newDatabaseKey{}, true)
}

// IsForNewDatabase reports whether ctx was marked by ForNewDatabase.
func IsForNewDatabase(ctx context.Context) bool {
	marked, _ := ctx.Value(newDatabaseKey{}).(bool)
	return marked
}
