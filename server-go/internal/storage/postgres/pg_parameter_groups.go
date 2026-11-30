package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

// parameterGroupTimeout bounds one store call: the ParameterGroupStore methods carry no context.
const parameterGroupTimeout = 10 * time.Second

// ParameterGroups keeps platform-wide parameter groups in the parameter_groups table,
// so every replica of the control plane serves the same ones.
type ParameterGroups struct{ db *sql.DB }

func NewParameterGroups(s *Store) *ParameterGroups { return &ParameterGroups{db: s.db} }

// Save inserts the group or replaces its description and parameters; its creation time stays.
func (p *ParameterGroups) Save(pg *domain.ParameterGroup) error {
	parameters, err := json.Marshal(pg.Parameters)
	if err != nil {
		return fmt.Errorf("marshal parameter group %s: %w", pg.Name, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), parameterGroupTimeout)
	defer cancel()
	_, err = p.db.ExecContext(ctx, `
		INSERT INTO parameter_groups (name, description, parameters_json, created_at, updated_at)
		VALUES ($1, $2, $3, COALESCE($4, now()), COALESCE($5, now()))
		ON CONFLICT (name) DO UPDATE SET
			description = EXCLUDED.description,
			parameters_json = EXCLUDED.parameters_json,
			updated_at = EXCLUDED.updated_at`,
		pg.Name, pg.Description, parameters, pg.CreatedAt, pg.UpdatedAt)
	if err != nil {
		return fmt.Errorf("save parameter group %s: %w", pg.Name, err)
	}
	return nil
}

// FindByName answers nil, nil for a name no group has.
func (p *ParameterGroups) FindByName(name string) (*domain.ParameterGroup, error) {
	ctx, cancel := context.WithTimeout(context.Background(), parameterGroupTimeout)
	defer cancel()
	pg, err := scanParameterGroup(p.db.QueryRowContext(ctx,
		`SELECT name, description, parameters_json, created_at, updated_at FROM parameter_groups WHERE name = $1`, name))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read parameter group %s: %w", name, err)
	}
	return pg, nil
}

func (p *ParameterGroups) FindAll() ([]*domain.ParameterGroup, error) {
	ctx, cancel := context.WithTimeout(context.Background(), parameterGroupTimeout)
	defer cancel()
	rows, err := p.db.QueryContext(ctx, `SELECT name, description, parameters_json, created_at, updated_at FROM parameter_groups ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("list parameter groups: %w", err)
	}
	defer rows.Close()
	groups := []*domain.ParameterGroup{}
	for rows.Next() {
		pg, err := scanParameterGroup(rows)
		if err != nil {
			return nil, fmt.Errorf("list parameter groups: %w", err)
		}
		groups = append(groups, pg)
	}
	return groups, rows.Err()
}

func (p *ParameterGroups) Delete(name string) error {
	ctx, cancel := context.WithTimeout(context.Background(), parameterGroupTimeout)
	defer cancel()
	if _, err := p.db.ExecContext(ctx, `DELETE FROM parameter_groups WHERE name = $1`, name); err != nil {
		return fmt.Errorf("delete parameter group %s: %w", name, err)
	}
	return nil
}

func scanParameterGroup(row rowScanner) (*domain.ParameterGroup, error) {
	var (
		pg                   domain.ParameterGroup
		parameters           []byte
		createdAt, updatedAt sql.NullTime
	)
	if err := row.Scan(&pg.Name, &pg.Description, &parameters, &createdAt, &updatedAt); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(parameters, &pg.Parameters); err != nil {
		return nil, fmt.Errorf("decode parameters of %s: %w", pg.Name, err)
	}
	if createdAt.Valid {
		pg.CreatedAt = &createdAt.Time
	}
	if updatedAt.Valid {
		pg.UpdatedAt = &updatedAt.Time
	}
	return &pg, nil
}
