package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"niuma/internal/domain"
)

// sortProjectVersionsNewestFirst is the order every listing returns: the latest version comes first.
func sortProjectVersionsNewestFirst(versions []*domain.ProjectVersion) {
	slices.SortFunc(versions, func(a, b *domain.ProjectVersion) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(b.ID, a.ID)
	})
}

func cloneProjectVersion(v *domain.ProjectVersion) *domain.ProjectVersion {
	if v == nil {
		return nil
	}
	cp := *v
	cp.RepoRefs = append([]domain.ProjectVersionRepo{}, v.RepoRefs...)
	cp.ReviewItems = make([]domain.ProjectVersionReviewItem, len(v.ReviewItems))
	for i, item := range v.ReviewItems {
		item.Evidence = append([]string(nil), item.Evidence...)
		cp.ReviewItems[i] = item
	}
	if v.ReviewedAt != nil {
		reviewedAt := *v.ReviewedAt
		cp.ReviewedAt = &reviewedAt
	}
	return &cp
}

func (m *MemoryStore) ListProjectVersions(_ context.Context, projectID string) ([]*domain.ProjectVersion, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*domain.ProjectVersion, 0)
	for _, v := range m.projectVersions {
		if v.ProjectID == projectID {
			out = append(out, cloneProjectVersion(v))
		}
	}
	sortProjectVersionsNewestFirst(out)
	return out, nil
}

func (m *MemoryStore) GetProjectVersion(_ context.Context, projectID, versionID string) (*domain.ProjectVersion, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	stored, ok := m.projectVersions[versionID]
	if !ok || stored.ProjectID != projectID {
		return nil, ErrNotFound
	}
	return cloneProjectVersion(stored), nil
}

func (m *MemoryStore) CreateProjectVersion(_ context.Context, v *domain.ProjectVersion) error {
	if v == nil || v.ID == "" || v.ProjectID == "" || v.Version == "" {
		return ErrInvalidInput
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.projects[v.ProjectID]; !ok {
		return ErrNotFound
	}
	for _, existing := range m.projectVersions {
		if existing.ProjectID == v.ProjectID && existing.Version == v.Version {
			return ErrConflict
		}
	}
	if m.projectVersions == nil {
		m.projectVersions = make(map[string]*domain.ProjectVersion)
	}
	m.projectVersions[v.ID] = cloneProjectVersion(v)
	return nil
}

func (m *MemoryStore) UpdateProjectVersionReview(_ context.Context, v *domain.ProjectVersion) error {
	if v == nil || v.ID == "" || v.ProjectID == "" {
		return ErrInvalidInput
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	stored, ok := m.projectVersions[v.ID]
	if !ok || stored.ProjectID != v.ProjectID {
		return ErrNotFound
	}
	saved := cloneProjectVersion(v)
	stored.ReviewStatus = saved.ReviewStatus
	stored.ReviewRunID = saved.ReviewRunID
	stored.ReviewError = saved.ReviewError
	stored.Summary = saved.Summary
	stored.ReviewItems = saved.ReviewItems
	stored.ReviewedAt = saved.ReviewedAt
	return nil
}

func (m *MemoryStore) DeleteProjectVersion(_ context.Context, projectID, versionID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	stored, ok := m.projectVersions[versionID]
	if !ok || stored.ProjectID != projectID {
		return ErrNotFound
	}
	delete(m.projectVersions, versionID)
	return nil
}

// failProjectVersionReviews is the share of FailInterruptedRuns that touches project versions.
func (m *MemoryStore) failProjectVersionReviews(reason string, now time.Time) int {
	count := 0
	for _, v := range m.projectVersions {
		if v.ReviewStatus.InFlight() {
			v.ReviewStatus = domain.ProjectVersionReviewFailed
			v.ReviewError = reason
			reviewedAt := now
			v.ReviewedAt = &reviewedAt
			count++
		}
	}
	return count
}

const projectVersionColumns = `id, project_id, version, repo_refs, review_status, review_run_id, review_error, summary, review_items, reviewed_at, created_by, created_at`

// jsonList keeps a nil slice from encoding as null: the JSONB columns hold an empty list instead.
func jsonList[T any](items []T) any {
	if items == nil {
		return []T{}
	}
	return items
}

func (p *PostgresStore) ListProjectVersions(ctx context.Context, projectID string) ([]*domain.ProjectVersion, error) {
	rows, err := p.pool.Query(ctx, `SELECT `+projectVersionColumns+`
		FROM project_versions WHERE project_id=$1 ORDER BY created_at DESC, id DESC`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*domain.ProjectVersion, 0)
	for rows.Next() {
		v, err := scanProjectVersion(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (p *PostgresStore) GetProjectVersion(ctx context.Context, projectID, versionID string) (*domain.ProjectVersion, error) {
	return scanProjectVersion(p.pool.QueryRow(ctx, `SELECT `+projectVersionColumns+`
		FROM project_versions WHERE project_id=$1 AND id=$2`, projectID, versionID))
}

func (p *PostgresStore) CreateProjectVersion(ctx context.Context, v *domain.ProjectVersion) error {
	if v == nil || v.ID == "" || v.ProjectID == "" || v.Version == "" {
		return ErrInvalidInput
	}
	refs, err := json.Marshal(jsonList(v.RepoRefs))
	if err != nil {
		return err
	}
	items, err := json.Marshal(jsonList(v.ReviewItems))
	if err != nil {
		return err
	}
	_, err = p.pool.Exec(ctx, `
		INSERT INTO project_versions (id, project_id, version, repo_refs, review_status, review_run_id, review_error, summary, review_items, reviewed_at, created_by, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		v.ID, v.ProjectID, v.Version, refs, string(v.ReviewStatus), v.ReviewRunID, v.ReviewError, v.Summary, items, v.ReviewedAt, v.CreatedBy, v.CreatedAt)
	if err != nil {
		// The same answers the in-memory store gives: no such project, or that version number taken.
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) {
			switch pgErr.Code {
			case "23503":
				return ErrNotFound
			case "23505":
				return ErrConflict
			}
		}
	}
	return err
}

func (p *PostgresStore) UpdateProjectVersionReview(ctx context.Context, v *domain.ProjectVersion) error {
	if v == nil || v.ID == "" || v.ProjectID == "" {
		return ErrInvalidInput
	}
	items, err := json.Marshal(jsonList(v.ReviewItems))
	if err != nil {
		return err
	}
	tag, err := p.pool.Exec(ctx, `
		UPDATE project_versions
		SET review_status=$3, review_run_id=$4, review_error=$5, summary=$6, review_items=$7, reviewed_at=$8
		WHERE project_id=$1 AND id=$2`,
		v.ProjectID, v.ID, string(v.ReviewStatus), v.ReviewRunID, v.ReviewError, v.Summary, items, v.ReviewedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *PostgresStore) DeleteProjectVersion(ctx context.Context, projectID, versionID string) error {
	tag, err := p.pool.Exec(ctx, `DELETE FROM project_versions WHERE project_id=$1 AND id=$2`, projectID, versionID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func scanProjectVersion(row pgx.Row) (*domain.ProjectVersion, error) {
	var v domain.ProjectVersion
	var refs, items []byte
	var status string
	if err := row.Scan(&v.ID, &v.ProjectID, &v.Version, &refs, &status, &v.ReviewRunID, &v.ReviewError, &v.Summary, &items, &v.ReviewedAt, &v.CreatedBy, &v.CreatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	v.ReviewStatus = domain.ProjectVersionReviewStatus(status)
	if err := json.Unmarshal(refs, &v.RepoRefs); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(items, &v.ReviewItems); err != nil {
		return nil, err
	}
	return &v, nil
}
