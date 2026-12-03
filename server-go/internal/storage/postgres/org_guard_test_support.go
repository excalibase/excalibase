//go:build integration || live

package postgres

import "fmt"

// RelaxOrgGuardForTests lets a test seed projects for orgs it never creates, by
// switching off the guard that refuses a project whose org has no row. Test
// harnesses call it once after opening a throwaway database; nothing in the
// server does. It also gives container_id a test default (SeedContainerDefaultsForTests).
func (s *Store) RelaxOrgGuardForTests() error {
	if _, err := s.db.Exec(`ALTER TABLE database_instances DISABLE TRIGGER database_instances_require_org`); err != nil {
		return fmt.Errorf("relax the org guard: %w", err)
	}
	if _, err := s.db.Exec(`ALTER TABLE projects DISABLE TRIGGER projects_require_org`); err != nil {
		return fmt.Errorf("relax the container org guard: %w", err)
	}
	return s.SeedContainerDefaultsForTests()
}
