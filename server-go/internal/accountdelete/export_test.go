package accountdelete

// SetStuckLimit shortens the stuck list, so a test need not make hundreds of accounts.
func (s *PostgresStore) SetStuckLimit(n int) { s.stuckLimit = n }
