package store

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"niuma/internal/domain"
)

var ErrDwsGroupConflict = errors.New("dws group already assigned")

func (m *MemoryStore) ListIMAccounts(_ context.Context, projectID string) ([]domain.IMAccount, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	items := []domain.IMAccount{}
	for _, item := range m.imAccounts {
		if projectID == "" || item.ProjectID == projectID {
			item.DwsGroupIDs = slices.Clone(item.DwsGroupIDs)
			items = append(items, item)
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	return items, nil
}

func (m *MemoryStore) SaveIMAccount(_ context.Context, item *domain.IMAccount) error {
	switch item.Platform {
	case domain.IMDingTalk, domain.IMFeishu, domain.IMWeCom:
	default:
		return ErrConflict
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.projects[item.ProjectID] == nil {
		return ErrNotFound
	}
	current, exists := m.imAccounts[item.ID]
	if exists && (current.ProjectID != item.ProjectID || current.AppKey != item.AppKey || current.Platform != item.Platform || current.Platform == domain.IMWeCom && current.RobotCode != item.RobotCode || current.Revision != item.Revision) ||
		!exists && item.Revision != 0 {
		return ErrConflict
	}
	for _, other := range m.imAccounts {
		if other.ID == item.ID {
			continue
		}
		if other.Platform != item.Platform {
			continue
		}
		if strings.EqualFold(other.AppKey, item.AppKey) && (item.Platform != domain.IMWeCom || other.RobotCode == item.RobotCode) {
			return ErrConflict
		}
		if item.Platform == domain.IMDingTalk && item.Enabled && item.PullContext && other.Enabled && other.PullContext {
			for _, id := range item.DwsGroupIDs {
				if slices.Contains(other.DwsGroupIDs, id) {
					return ErrDwsGroupConflict
				}
			}
		}
	}
	if m.imAccounts == nil {
		m.imAccounts = make(map[string]domain.IMAccount)
	}
	item.Revision++
	copied := *item
	copied.DwsGroupIDs = slices.Clone(item.DwsGroupIDs)
	m.imAccounts[item.ID] = copied
	return nil
}

const imAccountColumns = "id,project_id,name,mode,app_key,app_secret,robot_code,enabled,dws_group_ids,revision,pull_context,platform,callback_token,callback_aes_key"

func (p *PostgresStore) ListIMAccounts(ctx context.Context, projectID string) ([]domain.IMAccount, error) {
	rows, err := p.pool.Query(ctx, "SELECT "+imAccountColumns+" FROM im_accounts WHERE $1='' OR project_id=$1 ORDER BY id", projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []domain.IMAccount{}
	for rows.Next() {
		var a domain.IMAccount
		if err := rows.Scan(&a.ID, &a.ProjectID, &a.Name, &a.Mode, &a.AppKey, &a.AppSecret, &a.RobotCode, &a.Enabled, &a.DwsGroupIDs, &a.Revision, &a.PullContext, &a.Platform, &a.CallbackToken, &a.CallbackAESKey); err != nil {
			return nil, err
		}
		items = append(items, a)
	}
	return items, rows.Err()
}

func (p *PostgresStore) SaveIMAccount(ctx context.Context, a *domain.IMAccount) error {
	switch a.Platform {
	case domain.IMDingTalk, domain.IMFeishu, domain.IMWeCom:
	default:
		return ErrConflict
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// Serialize dws group ownership changes across projects.
	if _, err := tx.Exec(ctx, "LOCK TABLE im_accounts IN SHARE ROW EXCLUSIVE MODE"); err != nil {
		return err
	}
	groups := a.DwsGroupIDs
	if groups == nil {
		groups = []string{}
	}
	if a.Platform == domain.IMDingTalk && a.Enabled && a.PullContext && len(groups) > 0 {
		var conflict bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM im_accounts WHERE id<>$1 AND platform='dingtalk' AND enabled AND pull_context AND dws_group_ids && $2
		)`, a.ID, groups).Scan(&conflict); err != nil {
			return err
		}
		if conflict {
			return ErrDwsGroupConflict
		}
	}
	var rev int64
	if a.Revision == 0 {
		err = tx.QueryRow(ctx, `INSERT INTO im_accounts (`+imAccountColumns+`)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,1,$10,$11,$12,$13) RETURNING revision`,
			a.ID, a.ProjectID, a.Name, a.Mode, a.AppKey, a.AppSecret, a.RobotCode, a.Enabled, groups, a.PullContext, a.Platform, a.CallbackToken, a.CallbackAESKey).Scan(&rev)
	} else {
		err = tx.QueryRow(ctx, `UPDATE im_accounts SET name=$3, mode=$4, app_secret=$6, robot_code=$7, enabled=$8,
			dws_group_ids=$9, pull_context=$11, callback_token=$13, callback_aes_key=$14, revision=revision+1
			WHERE id=$1 AND platform=$12 AND (platform<>'wecom' OR robot_code=$7) AND project_id=$2 AND app_key=$5 AND revision=$10 RETURNING revision`,
			a.ID, a.ProjectID, a.Name, a.Mode, a.AppKey, a.AppSecret, a.RobotCode, a.Enabled, groups, a.Revision, a.PullContext, a.Platform, a.CallbackToken, a.CallbackAESKey).Scan(&rev)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrConflict
	}
	if err != nil {
		var conflict *pgconn.PgError
		if errors.As(err, &conflict) && conflict.Code == "23505" {
			return ErrConflict
		}
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	a.Revision = rev
	return nil
}

func (m *MemoryStore) ClaimIMGroup(_ context.Context, projectID, conversationID, messageID, accountID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.claimIMGroupLocked(projectID, conversationID, messageID, accountID), nil
}

func (m *MemoryStore) claimIMGroupLocked(projectID, conversationID, messageID, accountID string) bool {
	if m.imGroupClaims == nil {
		m.imGroupClaims = map[[3]string]string{}
	}
	key := [3]string{projectID, conversationID, messageID}
	if owner := m.imGroupClaims[key]; owner != "" {
		return owner == accountID
	}
	m.imGroupClaims[key] = accountID
	return true
}

func (p *PostgresStore) ClaimIMGroup(ctx context.Context, projectID, conversationID, messageID, accountID string) (bool, error) {
	return claimIMGroup(ctx, p.pool, projectID, conversationID, messageID, accountID)
}

func claimIMGroup(ctx context.Context, q imRowQuerier, projectID, conversationID, messageID, accountID string) (bool, error) {
	var owner string
	err := q.QueryRow(ctx, `INSERT INTO im_group_claims(project_id,conversation_id,platform_message_id,account_id)
	VALUES($1,$2,$3,$4) ON CONFLICT(project_id,conversation_id,platform_message_id)
	DO UPDATE SET account_id=im_group_claims.account_id RETURNING account_id`, projectID, conversationID, messageID, accountID).Scan(&owner)
	return owner == accountID, err
}
