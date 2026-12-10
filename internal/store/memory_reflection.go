package store

import (
	"context"
	"slices"
	"strings"

	"niuma/internal/domain"
)

func (m *MemoryStore) ListMemoryReflectionSamples(_ context.Context, projectID string, role domain.AgentRole, limit int) ([]*domain.Ticket, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	var samples []*domain.Ticket
	for _, tk := range m.tickets {
		if tk.ProjectID == projectID && tk.StatusRevision > m.reflectedStatus[[2]string{tk.ID, string(role)}] {
			samples = append(samples, tk)
		}
	}
	slices.SortFunc(samples, func(a, b *domain.Ticket) int {
		if cmp := a.UpdatedAt.Compare(b.UpdatedAt); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.ID, b.ID)
	})
	samples = samples[:min(len(samples), max(0, limit))]
	for i, tk := range samples {
		samples[i] = cloneTicket(tk)
	}
	return samples, nil
}

func (m *MemoryStore) CompleteMemoryReflection(_ context.Context, role domain.AgentRole, samples []*domain.Ticket, change *domain.AgentMemoryChange) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, tk := range samples {
		key := [2]string{tk.ID, string(role)}
		m.reflectedStatus[key] = max(m.reflectedStatus[key], tk.StatusRevision)
	}
	if change != nil {
		cp := *change
		m.memoryChanges = append(m.memoryChanges, &cp)
	}
	return nil
}

func (p *PostgresStore) ListMemoryReflectionSamples(ctx context.Context, projectID string, role domain.AgentRole, limit int) ([]*domain.Ticket, error) {
	return p.listTickets(ctx, `
		SELECT `+ticketColumns+`
		FROM tickets
		WHERE project_id=$1 AND status_revision > 0 AND status_revision > COALESCE((
			SELECT status_revision FROM memory_reflection_reviews WHERE ticket_id=tickets.id AND role=$2
		), 0)
		ORDER BY updated_at, id LIMIT $3`, projectID, string(role), max(0, limit))
}

func (p *PostgresStore) CompleteMemoryReflection(ctx context.Context, role domain.AgentRole, samples []*domain.Ticket, change *domain.AgentMemoryChange) error {
	ids := make([]string, 0, len(samples))
	revisions := make([]int64, 0, len(samples))
	for _, tk := range samples {
		ids = append(ids, tk.ID)
		revisions = append(revisions, tk.StatusRevision)
	}

	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, `
		INSERT INTO memory_reflection_reviews (ticket_id, role, status_revision)
		SELECT ticket_id, $1, revision FROM unnest($2::text[], $3::bigint[]) AS sample(ticket_id, revision)
		ON CONFLICT (ticket_id, role) DO UPDATE
		SET status_revision=GREATEST(memory_reflection_reviews.status_revision, EXCLUDED.status_revision)`,
		string(role), ids, revisions)
	if err != nil {
		return err
	}
	if change != nil {
		if err := recordMemoryChange(ctx, tx, change); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
