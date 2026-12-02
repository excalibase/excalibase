package domain

// DBAddressPool is which public address a project's database Services sit on
// (EXC-921). Every project is on the default pool; a platform admin moves a
// database under attack to the quarantine pool, so a flood against it is
// mitigated on an address no other tenant shares.
type DBAddressPool string

const (
	DBAddressPoolDefault    DBAddressPool = "default"
	DBAddressPoolQuarantine DBAddressPool = "quarantine"
)

// Valid reports whether the pool is one the database_endpoints CHECK accepts.
func (p DBAddressPool) Valid() bool {
	return p == DBAddressPoolDefault || p == DBAddressPoolQuarantine
}
