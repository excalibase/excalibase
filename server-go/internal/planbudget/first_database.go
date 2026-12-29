package planbudget

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/excalibase/provisioning-poc/internal/config"
	"github.com/excalibase/provisioning-poc/internal/domain"
)

// NewDatabase is the database a step makes: its plan, one copy's disk and how many copies run.
type NewDatabase struct {
	Tier      domain.TierType
	DiskBytes int64
	Copies    int64
}

// AdmitNewDatabase is Admit for a step that makes a database. An org whose credit is used up and that
// never had one may make the one Free database (EXC-1382); everything else is refused as Admit refuses it.
// database is read after delta has run, so delta may fill it in from what it reads under the org lock.
func (g *Gate) AdmitNewDatabase(ctx context.Context, tx Querier, orgID string, database *NewDatabase, delta Delta) error {
	return g.admit(ctx, tx, orgID, database, delta)
}

// firstDatabaseDisk is the disk of the one Free database an org at zero credit may still make: nothing
// unless its plan is Free, it holds no database now and it never had one.
func firstDatabaseDisk(ctx context.Context, q Querier, org zeroOrg) (int64, error) {
	holdsOne := slices.ContainsFunc(org.services, func(s ServiceUse) bool { return s.Kind == KindDatabase && s.Size.Services > 0 })
	if org.tier != string(domain.Free) || holdsOne {
		return 0, nil
	}
	var neverHadOne bool
	if err := q.QueryRowContext(ctx, `SELECT first_database_at IS NULL FROM orgs WHERE id = $1`, org.id).Scan(&neverHadOne); err != nil {
		return 0, fmt.Errorf("read whether the organization has had a database: %w", err)
	}
	if !neverHadOne {
		return 0, nil
	}
	return freeDatabaseDiskBytes(ctx, q)
}

// freeDatabaseDiskBytes is the disk of the Free database plan: the stored plan, the built-in one when none is stored.
func freeDatabaseDiskBytes(ctx context.Context, q Querier) (int64, error) {
	var size string
	err := q.QueryRowContext(ctx, `SELECT storage_size FROM tier_configs WHERE tier = $1`, string(domain.Free)).Scan(&size)
	if errors.Is(err, sql.ErrNoRows) {
		plan, planErr := config.GetTierConfig(domain.Free)
		size, err = plan.StorageSize, planErr
	}
	if err != nil {
		return 0, fmt.Errorf("read the Free database plan: %w", err)
	}
	return ParseBytes(size)
}

// zeroOrg is an org whose credit is used up and what it holds now.
type zeroOrg struct {
	id, tier     string
	services     []ServiceUse
	used, budget Size
}

// ceilingAtZero is the frozen ceiling, with disk room for the one first database when this step makes it.
func (g *Gate) ceilingAtZero(ctx context.Context, q Querier, org zeroOrg, database *NewDatabase) (Size, error) {
	ceiling := g.FrozenCeiling(org.tier, org.used, org.budget)
	if database == nil || database.Tier != domain.Free || database.Copies != 1 {
		return ceiling, nil
	}
	free, err := firstDatabaseDisk(ctx, q, org)
	if err != nil {
		return Size{}, err
	}
	if free > 0 && database.DiskBytes <= free {
		ceiling.DiskBytes = min(org.budget.DiskBytes, org.used.DiskBytes+database.DiskBytes)
	}
	return ceiling, nil
}

// reportAtZero is the ceiling shown at zero credit: the disk of a first database still open counts as left.
func (g *Gate) reportAtZero(ctx context.Context, q Querier, org zeroOrg) (Size, error) {
	ceiling := g.FrozenCeiling(org.tier, org.used, org.budget)
	free, err := firstDatabaseDisk(ctx, q, org)
	if err != nil {
		return Size{}, err
	}
	if free > 0 {
		ceiling.DiskBytes = min(org.budget.DiskBytes, org.used.DiskBytes+free)
	}
	return ceiling, nil
}
