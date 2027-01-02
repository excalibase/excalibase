package postgres

import (
	"context"
	"database/sql"

	"github.com/excalibase/provisioning-poc/internal/domain"
)

const listProjectMembersSQL = `SELECT m.project_id, m.org_id, m.user_id, m.role, m.created_at, u.email, u.username
		 FROM project_members m JOIN users u ON m.user_id = u.id
		 WHERE (m.container_id = (SELECT container_id FROM database_instances WHERE project_id = $1)
	OR (m.container_id IS NULL AND m.project_id = $1))`

func (s *Store) ListProjectMembers(ctx context.Context, projectID string) ([]*domain.ProjectMember, error) {
	rows, err := s.db.QueryContext(ctx,
		listProjectMembersSQL, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var members []*domain.ProjectMember
	for rows.Next() {
		m := &domain.ProjectMember{}
		var createdAt sql.NullTime
		if err := rows.Scan(&m.ProjectID, &m.OrgID, &m.UserID, &m.Role, &createdAt, &m.Email, &m.Username); err != nil {
			return nil, err
		}
		if createdAt.Valid {
			m.CreatedAt = &domain.FlexTime{Time: createdAt.Time}
		}
		members = append(members, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return members, nil
}

const getProjectMemberSQL = `SELECT m.project_id, m.org_id, m.user_id, m.role, m.created_at, u.email, u.username
		 FROM project_members m JOIN users u ON m.user_id = u.id
		 WHERE (m.container_id = (SELECT container_id FROM database_instances WHERE project_id = $1)
	OR (m.container_id IS NULL AND m.project_id = $1)) AND m.user_id = $2`

func (s *Store) GetProjectMember(ctx context.Context, projectID, userID string) (*domain.ProjectMember, error) {
	m := &domain.ProjectMember{}
	var createdAt sql.NullTime
	err := s.db.QueryRowContext(ctx,
		getProjectMemberSQL, projectID, userID,
	).Scan(&m.ProjectID, &m.OrgID, &m.UserID, &m.Role, &createdAt, &m.Email, &m.Username)
	if err != nil {
		return nil, readOrGone("project member", err)
	}
	if createdAt.Valid {
		m.CreatedAt = &domain.FlexTime{Time: createdAt.Time}
	}
	return m, nil
}
