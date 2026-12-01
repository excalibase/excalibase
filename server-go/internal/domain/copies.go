package domain

import "fmt"

// MaxDatabaseCopies is the most copies one database runs (EXC-952).
const MaxDatabaseCopies = 3

// ValidCopies reports whether a database of the engine may run that many copies:
// Postgres 1, 2 or 3; MySQL 1 or 3, since MOCO elects by a majority and needs an odd count.
func ValidCopies(engine DatabaseType, copies int) bool {
	if copies < 1 || copies > MaxDatabaseCopies {
		return false
	}
	return engine != MySQL || copies%2 == 1
}

// CopiesError is the plain refusal for a copy count the engine does not run.
func CopiesError(engine DatabaseType, copies int) error {
	if engine == MySQL {
		return fmt.Errorf("copies must be 1 or 3 for MySQL, not %d", copies)
	}
	return fmt.Errorf("copies must be 1, 2 or 3, not %d", copies)
}
