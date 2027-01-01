package duework

// NewerAfterTheLook is Postgres as a claim finds it when a newer one, number 9, comes and goes between its first look at the
// number and its lock.
func NewerAfterTheLook() sqlDialect {
	d := Postgres
	d.take = `WITH newer AS (UPDATE excalibase_claim.shown SET number = 9) SELECT CASE WHEN pg_try_advisory_lock((1163412808::bigint << 32) | 1479) THEN 1 ELSE 0 END`
	return d
}
