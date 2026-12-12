package store

import (
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"niuma/internal/domain"
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

const migrationAdvisoryLockID int64 = 0x4e69754d6101 // "NiuMa\x01"

type embeddedMigration struct {
	version  string
	sql      string
	checksum string
}

func loadEmbeddedMigrations(fsys fs.FS) ([]embeddedMigration, error) {
	entries, err := fs.ReadDir(fsys, "migrations")
	if err != nil {
		return nil, fmt.Errorf("read embedded migrations: %w", err)
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".sql") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	out := make([]embeddedMigration, 0, len(names))
	for _, name := range names {
		raw, err := fs.ReadFile(fsys, path.Join("migrations", name))
		if err != nil {
			return nil, fmt.Errorf("read migration %s: %w", name, err)
		}
		sum := sha256.Sum256(raw)
		out = append(out, embeddedMigration{
			version:  name,
			sql:      string(raw),
			checksum: hex.EncodeToString(sum[:]),
		})
	}
	return out, nil
}

// PostgresStore implements Store backed by PostgreSQL + pgvector via pgxpool.
type PostgresStore struct {
	pool    *pgxpool.Pool
	changes changeBus
}

func (p *PostgresStore) SetChangeNotifier(fn Notifier) { p.changes.set(fn) }

func NewPostgresStore(ctx context.Context, connURL string) (*PostgresStore, error) {
	pool, err := pgxpool.New(ctx, connURL)
	if err != nil {
		return nil, fmt.Errorf("connect postgres: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("ping postgres: %w", err)
	}
	ps := &PostgresStore{pool: pool}
	if err := ps.Migrate(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("migrate postgres: %w", err)
	}
	return ps, nil
}

func (p *PostgresStore) Close() { p.pool.Close() }

// Migrate applies embedded migrations/*.sql in lexical order under a PG advisory lock.
// shortcut: each file runs inside one transaction (CREATE INDEX CONCURRENTLY unsupported), add a -- no-tx header or switch to goose when needed.
func (p *PostgresStore) Migrate(ctx context.Context) error {
	migs, err := loadEmbeddedMigrations(migrationFiles)
	if err != nil {
		return err
	}
	conn, err := p.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire migration connection: %w", err)
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, migrationAdvisoryLockID); err != nil {
		return fmt.Errorf("acquire migration advisory lock: %w", err)
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = conn.Exec(unlockCtx, `SELECT pg_advisory_unlock($1)`, migrationAdvisoryLockID)
	}()

	if _, err := conn.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migrations (
			version TEXT PRIMARY KEY,
			checksum TEXT NOT NULL,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
		)`); err != nil {
		return fmt.Errorf("ensure schema_migrations: %w", err)
	}

	applied := map[string]string{}
	rows, err := conn.Query(ctx, `SELECT version, checksum FROM schema_migrations`)
	if err != nil {
		return fmt.Errorf("query schema_migrations: %w", err)
	}
	for rows.Next() {
		var ver, sum string
		if err := rows.Scan(&ver, &sum); err != nil {
			rows.Close()
			return err
		}
		applied[ver] = sum
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	for _, m := range migs {
		if prevSum, ok := applied[m.version]; ok {
			if prevSum != m.checksum {
				return fmt.Errorf("migration %s checksum mismatch: applied=%s current=%s", m.version, prevSum, m.checksum)
			}
			continue
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin migration %s: %w", m.version, err)
		}
		if _, err := tx.Exec(ctx, m.sql); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("apply migration %s: %w", m.version, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version, checksum) VALUES ($1, $2)`, m.version, m.checksum); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("record migration %s: %w", m.version, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit migration %s: %w", m.version, err)
		}
	}
	return nil
}

func (p *PostgresStore) CreateUser(ctx context.Context, u *domain.User) error {
	_, err := p.pool.Exec(ctx, `
		INSERT INTO users (id, username, display_name, password_hash, role, dingtalk_user_id, active, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		u.ID, u.Username, u.DisplayName, u.PasswordHash, string(u.Role), u.DingTalkUserID, u.Active, u.CreatedAt, u.UpdatedAt)
	if err != nil && strings.Contains(err.Error(), "duplicate key") {
		return ErrConflict
	}
	return err
}

const userColumns = `id, username, display_name, password_hash, role, dingtalk_user_id, active, created_at, updated_at, auth_source`

func (p *PostgresStore) GetOrCreateLDAPUser(ctx context.Context, u *domain.User) (*domain.User, error) {
	return p.scanUser(p.pool.QueryRow(ctx, `
		INSERT INTO users (id, username, display_name, password_hash, role, active, created_at, updated_at, auth_source)
		VALUES ($1,$2,$3,'',$4,TRUE,$5,$5,'ldap')
		ON CONFLICT (auth_source, username) DO UPDATE SET username=EXCLUDED.username
		RETURNING `+userColumns, u.ID, u.Username, u.DisplayName, string(domain.RoleEngineer), u.CreatedAt))
}

func (p *PostgresStore) GetUserByID(ctx context.Context, id string) (*domain.User, error) {
	return p.scanUser(p.pool.QueryRow(ctx, `SELECT `+userColumns+` FROM users WHERE id=$1`, id))
}

func (p *PostgresStore) GetUserByUsername(ctx context.Context, username string) (*domain.User, error) {
	return p.scanUser(p.pool.QueryRow(ctx, `SELECT `+userColumns+` FROM users WHERE username=$1 AND auth_source='local'`, username))
}

func (p *PostgresStore) ListUsers(ctx context.Context) ([]*domain.User, error) {
	rows, err := p.pool.Query(ctx, `SELECT `+userColumns+` FROM users ORDER BY created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*domain.User
	for rows.Next() {
		u, err := p.scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (p *PostgresStore) UpdateUser(ctx context.Context, u *domain.User) error {
	tag, err := p.pool.Exec(ctx, `
		UPDATE users
		SET display_name=$2, password_hash=$3, role=$4, dingtalk_user_id=$5, active=$6, updated_at=$7
		WHERE id=$1`,
		u.ID, u.DisplayName, u.PasswordHash, string(u.Role), u.DingTalkUserID, u.Active, u.UpdatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *PostgresStore) DeleteUser(ctx context.Context, id string) error {
	tag, err := p.pool.Exec(ctx, `DELETE FROM users WHERE id=$1`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *PostgresStore) scanUser(row pgx.Row) (*domain.User, error) {
	var u domain.User
	var role, source string
	if err := row.Scan(&u.ID, &u.Username, &u.DisplayName, &u.PasswordHash, &role, &u.DingTalkUserID, &u.Active, &u.CreatedAt, &u.UpdatedAt, &source); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	u.Role = domain.UserRole(role)
	u.AuthSource = domain.AuthSource(source)
	return &u, nil
}

func (p *PostgresStore) CreateProject(ctx context.Context, prj *domain.Project) error {
	cfgRaw, _ := json.Marshal(prj.AgentConfig)
	_, err := p.pool.Exec(ctx, `
		WITH reserved AS (INSERT INTO project_keys (key) VALUES (upper($2::text)) RETURNING key)
		INSERT INTO projects (id, key, name, description, profile_md, agent_config, status, created_at, updated_at)
		SELECT $1,$2,$3,$4,$5,$6,$7,$8,$9 FROM reserved`,
		prj.ID, prj.Key, prj.Name, prj.Description, prj.ProfileMD, cfgRaw, prj.Status, prj.CreatedAt, prj.UpdatedAt)
	if err != nil && strings.Contains(err.Error(), "duplicate key") {
		return ErrConflict
	}
	return err
}

func (p *PostgresStore) GetProject(ctx context.Context, id string) (*domain.Project, error) {
	return p.scanProject(p.pool.QueryRow(ctx, `SELECT id, key, name, description, profile_md, agent_config, status, created_at, updated_at FROM projects WHERE id=$1`, id))
}

func (p *PostgresStore) ListProjects(ctx context.Context) ([]*domain.Project, error) {
	rows, err := p.pool.Query(ctx, `SELECT id, key, name, description, profile_md, agent_config, status, created_at, updated_at FROM projects ORDER BY created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*domain.Project
	for rows.Next() {
		prj, err := p.scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, prj)
	}
	return out, rows.Err()
}

func (p *PostgresStore) UpdateProject(ctx context.Context, prj *domain.Project) error {
	cfgRaw, _ := json.Marshal(prj.AgentConfig)
	tag, err := p.pool.Exec(ctx, `
		UPDATE projects SET description=$2, profile_md=$3, agent_config=$4, status=$5, updated_at=$6 WHERE id=$1`,
		prj.ID, prj.Description, prj.ProfileMD, cfgRaw, prj.Status, prj.UpdatedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *PostgresStore) RenameProject(ctx context.Context, id, name string) error {
	tag, err := p.pool.Exec(ctx, `UPDATE projects SET name=$2, updated_at=$3 WHERE id=$1`, id, name, time.Now().UTC())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *PostgresStore) DeleteProject(ctx context.Context, id, confirmation string) error {
	return pgx.BeginFunc(ctx, p.pool, func(tx pgx.Tx) error {
		var expected string
		err := tx.QueryRow(ctx, `SELECT key || '/' || name FROM projects WHERE id=$1 FOR UPDATE`, id).Scan(&expected)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if confirmation != expected {
			return ErrConflict
		}
		for _, query := range []string{
			`DELETE FROM projects WHERE id=$1`,
			`DELETE FROM im_group_claims WHERE project_id=$1`,
			`DELETE FROM im_inbox WHERE payload->>'ProjectID'=$1`,
			`DELETE FROM im_outbox WHERE payload->>'ProjectID'=$1`,
		} {
			if _, err := tx.Exec(ctx, query, id); err != nil {
				return err
			}
		}
		return nil
	})
}

func (p *PostgresStore) scanProject(row pgx.Row) (*domain.Project, error) {
	var prj domain.Project
	var cfgRaw []byte
	if err := row.Scan(&prj.ID, &prj.Key, &prj.Name, &prj.Description, &prj.ProfileMD, &cfgRaw, &prj.Status, &prj.CreatedAt, &prj.UpdatedAt); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	prj.AgentConfig = domain.DefaultProjectAgentConfig()
	_ = json.Unmarshal(cfgRaw, &prj.AgentConfig)
	return &prj, nil
}

const projectRepoColumns = `id, project_id, name, description, url, prod_branch, auth_type, username, secret, created_at, updated_at, last_synced_at, last_sync_error`

func (p *PostgresStore) ListProjectRepos(ctx context.Context, projectID string) ([]*domain.ProjectRepo, error) {
	rows, err := p.pool.Query(ctx, `SELECT `+projectRepoColumns+` FROM project_repos WHERE project_id=$1 ORDER BY created_at ASC`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*domain.ProjectRepo, 0)
	for rows.Next() {
		r, err := p.scanProjectRepo(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := p.followCurrentVersion(ctx, out); err != nil {
		return nil, err
	}
	return out, nil
}

func (p *PostgresStore) GetProjectRepo(ctx context.Context, projectID, repoID string) (*domain.ProjectRepo, error) {
	r, err := p.scanProjectRepo(p.pool.QueryRow(ctx, `SELECT `+projectRepoColumns+` FROM project_repos WHERE project_id=$1 AND id=$2`, projectID, repoID))
	if err != nil {
		return nil, err
	}
	if err := p.followCurrentVersion(ctx, []*domain.ProjectRepo{r}); err != nil {
		return nil, err
	}
	return r, nil
}

func (p *PostgresStore) CreateProjectRepo(ctx context.Context, r *domain.ProjectRepo) error {
	_, err := p.pool.Exec(ctx, `
		INSERT INTO project_repos (id, project_id, name, description, url, prod_branch, auth_type, username, secret, created_at, updated_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		r.ID, r.ProjectID, r.Name, r.Description, r.URL, r.ProdBranch, string(r.AuthType), r.Username, r.Secret, r.CreatedAt, r.UpdatedAt)
	if err != nil && strings.Contains(err.Error(), "duplicate key") {
		return ErrConflict
	}
	return err
}

func (p *PostgresStore) UpdateProjectRepo(ctx context.Context, r *domain.ProjectRepo) error {
	tag, err := p.pool.Exec(ctx, `
		UPDATE project_repos
		SET name=$3, description=$4, url=$5, prod_branch=$6, auth_type=$7, username=$8, secret=$9, updated_at=$10
		WHERE project_id=$1 AND id=$2`,
		r.ProjectID, r.ID, r.Name, r.Description, r.URL, r.ProdBranch, string(r.AuthType), r.Username, r.Secret, r.UpdatedAt)
	if err != nil {
		if strings.Contains(err.Error(), "duplicate key") {
			return ErrConflict
		}
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *PostgresStore) RecordProjectRepoSync(ctx context.Context, projectID, repoID string, syncedAt time.Time, syncErr string) error {
	var lastSyncedAt *time.Time
	if !syncedAt.IsZero() {
		lastSyncedAt = &syncedAt
	}
	tag, err := p.pool.Exec(ctx, `
		UPDATE project_repos
		SET last_synced_at=COALESCE($3, last_synced_at), last_sync_error=$4
		WHERE project_id=$1 AND id=$2`,
		projectID, repoID, lastSyncedAt, syncErr)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *PostgresStore) DeleteProjectRepo(ctx context.Context, projectID, repoID string) error {
	tag, err := p.pool.Exec(ctx, `DELETE FROM project_repos WHERE project_id=$1 AND id=$2`, projectID, repoID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (p *PostgresStore) scanProjectRepo(row pgx.Row) (*domain.ProjectRepo, error) {
	var r domain.ProjectRepo
	var authType string
	if err := row.Scan(&r.ID, &r.ProjectID, &r.Name, &r.Description, &r.URL, &r.ProdBranch, &authType, &r.Username, &r.Secret, &r.CreatedAt, &r.UpdatedAt, &r.LastSyncedAt, &r.LastSyncError); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	r.AuthType = domain.RepoAuthType(authType)
	r.HasSecret = r.Secret != ""
	return &r, nil
}

func (p *PostgresStore) NextTicketNumber(ctx context.Context, projectID, projectKey string) (string, error) {
	var number int64
	err := p.pool.QueryRow(ctx, `
		INSERT INTO ticket_counters (project_id, last_number)
		SELECT $1, COALESCE(MAX(substring(number FROM '-([0-9]+)$')::bigint), 0) + 1
		FROM tickets WHERE project_id=$1
		ON CONFLICT (project_id) DO UPDATE SET last_number=ticket_counters.last_number + 1
		RETURNING last_number`, projectID).Scan(&number)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s-%d", projectKey, number), nil
}

func (p *PostgresStore) CreateTicket(ctx context.Context, t *domain.Ticket, events ...*domain.TicketEvent) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var concRaw []byte
	if t.AIConclusion != nil {
		concRaw, _ = json.Marshal(t.AIConclusion)
	}
	snapRaw, _ := json.Marshal(t.RepoSnapshots)
	partRaw := marshalParticipants(t.Participants)
	_, err = tx.Exec(ctx, `
		INSERT INTO tickets (
			id, project_id, number, title, summary, status, handling_mode, kind, priority, category,
			issue_kind, affected_version, fixed_version, fix_ref, fixed_at, fixed_by,
			reporter_id, reporter_name, participants, conversation_id, assignee_user_id,
			ai_conclusion, human_conclusion_md, resolution, repo_snapshots, tech_assist_prompt,
			answered_at, closed_at, reopened_count, last_activity_at, created_at, updated_at,
			source_channel, conversation_type, active_assist_id, source_account_id
		) VALUES (
			$1,$2,$3,$4,$5,$6,$7,$8,$9,$10,
			$11,$12,$13,$14,$15,$16,
			$17,$18,$19,$20,$21,
			$22,$23,$24,$25,$26,
			$27,$28,$29,$30,$31,$32,
			$33,$34,$35,$36
		)`,
		t.ID, t.ProjectID, t.Number, t.Title, t.Summary, string(t.Status), string(t.HandlingMode), t.Kind, t.Priority, t.Category,
		string(t.IssueKind), t.AffectedVersion, t.FixedVersion, t.FixRef, t.FixedAt, t.FixedBy,
		t.ReporterID, t.ReporterName, partRaw, t.ConversationID, t.AssigneeUserID,
		concRaw, t.HumanConclusionMD, t.Resolution, snapRaw, t.TechAssistPrompt,
		t.AnsweredAt, t.ClosedAt, t.ReopenedCount, t.LastActivityAt, t.CreatedAt, t.UpdatedAt,
		t.SourceChannel, t.ConversationType, nullIfEmpty(t.ActiveAssistID), t.SourceAccountID)
	if err != nil {
		return mapWriteErr(err)
	}
	for _, ev := range events {
		if err := insertEvent(ctx, tx, ev, true); err != nil {
			return err
		}
	}
	if err := recordIMEffect(ctx, tx, t.ID); err != nil {
		return err
	}
	if ack := imAcknowledgement(ctx, t); ack.ID != "" {
		if _, err := insertIMDelivery(ctx, tx, ack); err != nil {
			return err
		}
	}
	if err := seedSymptom(ctx, tx, t, events); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	p.changes.emit(Change{Kind: "ticket", ProjectID: t.ProjectID, TicketID: t.ID})
	return nil
}

const ticketColumns = `id, project_id, number, title, summary, status, handling_mode, kind, priority, category,
			issue_kind, affected_version, fixed_version, fix_ref, fixed_at, fixed_by,
			reporter_id, reporter_name, participants, conversation_id, assignee_user_id,
			ai_conclusion, human_conclusion_md, resolution, repo_snapshots, tech_assist_prompt,
			answered_at, closed_at, reopened_count, last_activity_at, created_at, updated_at, revision,
			source_channel, conversation_type, COALESCE(active_assist_id, ''), source_account_id, status_revision`

func (p *PostgresStore) GetTicket(ctx context.Context, id string) (*domain.Ticket, error) {
	return p.scanTicket(p.pool.QueryRow(ctx, `
		SELECT `+ticketColumns+`
		FROM tickets WHERE id=$1`, id))
}

func (p *PostgresStore) ListTickets(ctx context.Context, f TicketFilter) ([]*domain.Ticket, error) {
	return p.listTickets(ctx, `
		SELECT `+ticketColumns+`
		FROM tickets
		WHERE ($1='' OR project_id=$1)
		  AND ($2='' OR status=$2)
		  AND ($3='' OR handling_mode=$3)
		  AND ($4='' OR issue_kind=$4)
		  AND ($6='' OR conversation_id=$6)
          AND ($7='' OR source_account_id=$7)
          AND ($5='' OR number ILIKE '%'||$5||'%' OR title ILIKE '%'||$5||'%' OR reporter_name ILIKE '%'||$5||'%')
		ORDER BY updated_at DESC`,
		f.ProjectID, string(f.Status), string(f.HandlingMode), string(f.IssueKind), strings.TrimSpace(f.Query), f.ConversationID, f.AccountID)
}

func (p *PostgresStore) listTickets(ctx context.Context, query string, args ...any) ([]*domain.Ticket, error) {
	rows, err := p.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*domain.Ticket
	for rows.Next() {
		tk, err := p.scanTicket(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, tk)
	}
	return out, rows.Err()
}

func (p *PostgresStore) UpdateTicket(ctx context.Context, t *domain.Ticket, events ...*domain.TicketEvent) error {
	_, err := p.CommitTicketWrite(ctx, t, nil, 0, events, nil)
	return err
}

func (p *PostgresStore) updateTicketTx(ctx context.Context, tx pgx.Tx, t *domain.Ticket, events []*domain.TicketEvent) (int64, error) {
	var review bool
	var previousStatus string
	err := tx.QueryRow(ctx, `SELECT status,status='closed' AND resolution IN ('fixed','resolved','reporter_confirmed') AND
		(status<>$2 OR resolution<>$3 OR human_conclusion_md<>$4 OR fixed_version<>$5 OR affected_version<>$6 OR
		 ai_conclusion IS DISTINCT FROM $7::jsonb OR fix_ref<>$8) FROM tickets WHERE id=$1 FOR UPDATE`,
		t.ID, string(t.Status), t.Resolution, t.HumanConclusionMD, t.FixedVersion, t.AffectedVersion, marshalDuplicateConclusion(t.AIConclusion), t.FixRef).Scan(&previousStatus, &review)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	revision, err := updateTicketRow(ctx, tx, t)
	if err != nil {
		return 0, err
	}
	for _, ev := range events {
		if ev != nil && ev.SteersTicketAgent() {
			cp := *ev
			cp.AgentInputRevision = revision
			ev = &cp
		}
		if err := insertEvent(ctx, tx, ev, false); err != nil {
			return 0, err
		}
	}
	if err := recordIMEffect(ctx, tx, t.ID); err != nil {
		return 0, err
	}
	if t.HandlingMode == domain.HandlingModeHuman {
		if err := cancelPendingIM(ctx, tx, t.ID); err != nil {
			return 0, err
		}
	}
	if out := imAppendAcknowledgement(ctx, t); out.ID != "" {
		if _, err := insertIMDelivery(ctx, tx, out); err != nil {
			return 0, err
		}
	}
	if out := imStatusDelivery(t, domain.TicketStatus(previousStatus), events); out.ID != "" {
		if _, err := insertIMDelivery(ctx, tx, out); err != nil {
			return 0, err
		}
	}
	if previousStatus != "closed" && t.Status == domain.TicketStatusClosed {
		var target string
		err := tx.QueryRow(ctx, `SELECT original_id FROM ticket_duplicates WHERE ticket_id=$1 AND payload->>'state'='active'`, t.ID).Scan(&target)
		if err == nil {
			if err := queueKBReview(ctx, tx, target, t.Resolution == "unresolved", true); err != nil {
				return 0, err
			}
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return 0, err
		}
	}
	if review {
		if err := queueKBReview(ctx, tx, t.ID, true, true); err != nil {
			return 0, err
		}
		if _, err := tx.Exec(ctx, `UPDATE ticket_duplicates SET payload=jsonb_set(payload,'{state}','"needs_review"') WHERE original_id=$1`, t.ID); err != nil {
			return 0, err
		}
	}
	if ev := assistRequestEvent(events); ev != nil {
		var targets []domain.TechAssistTarget
		if err := tx.QueryRow(ctx, "SELECT coalesce(nullif(agent_config->'notify_policy'->'tech_assist_targets','null'::jsonb),'[]'::jsonb) FROM projects WHERE id=$1", t.ProjectID).Scan(&targets); err != nil {
			return 0, err
		}
		if err := insertAssistDeliveries(ctx, tx, NewAssistDeliveries(targets, t.ID, ev.ID, "initial", ev.CreatedAt)); err != nil {
			return 0, err
		}
	}
	return revision, nil
}

func marshalDuplicateConclusion(c *domain.Conclusion) []byte {
	if c == nil {
		return nil
	}
	b, _ := json.Marshal(c)
	return b
}

func marshalParticipants(list []domain.TicketParticipant) []byte {
	if len(list) == 0 {
		return []byte("[]")
	}
	b, err := json.Marshal(list)
	if err != nil {
		return []byte("[]")
	}
	return b
}

func (p *PostgresStore) scanTicket(row pgx.Row) (*domain.Ticket, error) {
	var t domain.Ticket
	var status, mode, issueKind string
	var concRaw, snapRaw, partRaw []byte
	if err := row.Scan(
		&t.ID, &t.ProjectID, &t.Number, &t.Title, &t.Summary, &status, &mode, &t.Kind, &t.Priority, &t.Category,
		&issueKind, &t.AffectedVersion, &t.FixedVersion, &t.FixRef, &t.FixedAt, &t.FixedBy,
		&t.ReporterID, &t.ReporterName, &partRaw, &t.ConversationID, &t.AssigneeUserID,
		&concRaw, &t.HumanConclusionMD, &t.Resolution, &snapRaw, &t.TechAssistPrompt,
		&t.AnsweredAt, &t.ClosedAt, &t.ReopenedCount, &t.LastActivityAt, &t.CreatedAt, &t.UpdatedAt, &t.Revision,
		&t.SourceChannel, &t.ConversationType, &t.ActiveAssistID, &t.SourceAccountID, &t.StatusRevision,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	t.Status = domain.TicketStatus(status)
	t.HandlingMode = domain.HandlingMode(mode)
	t.IssueKind = domain.IssueKind(issueKind)
	t.Priority = domain.NormalizePriority(t.Priority)
	if len(partRaw) > 0 {
		_ = json.Unmarshal(partRaw, &t.Participants)
	}
	if len(concRaw) > 0 {
		var c domain.Conclusion
		if json.Unmarshal(concRaw, &c) == nil {
			t.AIConclusion = &c
		}
	}
	if len(snapRaw) > 0 {
		_ = json.Unmarshal(snapRaw, &t.RepoSnapshots)
	}
	return &t, nil
}

func (p *PostgresStore) AppendTicketEvent(ctx context.Context, ev *domain.TicketEvent) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := insertEvent(ctx, tx, ev, false); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	p.changes.emit(Change{Kind: "ticket", TicketID: ev.TicketID})
	return nil
}

func (p *PostgresStore) ListTicketEvents(ctx context.Context, ticketID string) ([]*domain.TicketEvent, error) {
	rows, err := p.pool.Query(ctx, `SELECT id, ticket_id, type, actor, payload, created_at, COALESCE(source_key, ''), agent_trigger, agent_input_revision FROM ticket_events WHERE ticket_id=$1 ORDER BY created_at ASC, id ASC`, ticketID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*domain.TicketEvent
	for rows.Next() {
		var ev domain.TicketEvent
		if err := rows.Scan(&ev.ID, &ev.TicketID, &ev.Type, &ev.Actor, &ev.Payload, &ev.CreatedAt, &ev.SourceKey, &ev.AgentTrigger, &ev.AgentInputRevision); err != nil {
			return nil, err
		}
		out = append(out, &ev)
	}
	return out, rows.Err()
}

func (p *PostgresStore) CreateAgentRun(ctx context.Context, r *domain.AgentRun) error {
	_, err := p.pool.Exec(ctx, `
		INSERT INTO agent_runs (id, project_id, ticket_id, role, model, trigger, status, stop_reason, tokens_in, tokens_out, started_at, ended_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`,
		r.ID, r.ProjectID, r.TicketID, string(r.Role), r.Model, r.Trigger, r.Status, r.StopReason, r.TokensIn, r.TokensOut, r.StartedAt, r.EndedAt)
	if err != nil {
		return err
	}
	p.changes.emit(Change{Kind: "run", ProjectID: r.ProjectID, TicketID: r.TicketID, RunID: r.ID})
	return nil
}

func (p *PostgresStore) UpdateAgentRun(ctx context.Context, r *domain.AgentRun) error {
	tag, err := p.pool.Exec(ctx, `UPDATE agent_runs SET status=$2, stop_reason=$3, tokens_in=$4, tokens_out=$5, ended_at=$6 WHERE id=$1`,
		r.ID, r.Status, r.StopReason, r.TokensIn, r.TokensOut, r.EndedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	p.changes.emit(Change{Kind: "run", ProjectID: r.ProjectID, TicketID: r.TicketID, RunID: r.ID})
	return nil
}

func (p *PostgresStore) ListAgentRuns(ctx context.Context, ticketID string) ([]*domain.AgentRun, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT id, project_id, ticket_id, role, model, trigger, status, stop_reason, tokens_in, tokens_out, started_at, ended_at
		FROM agent_runs WHERE ($1='' OR ticket_id=$1) ORDER BY started_at DESC`, ticketID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*domain.AgentRun
	for rows.Next() {
		var r domain.AgentRun
		var role string
		if err := rows.Scan(&r.ID, &r.ProjectID, &r.TicketID, &role, &r.Model, &r.Trigger, &r.Status, &r.StopReason, &r.TokensIn, &r.TokensOut, &r.StartedAt, &r.EndedAt); err != nil {
			return nil, err
		}
		r.Role = domain.AgentRole(role)
		out = append(out, &r)
	}
	return out, rows.Err()
}

func (p *PostgresStore) AppendAgentEvent(ctx context.Context, ev *domain.AgentEvent) error {
	_, err := p.pool.Exec(ctx, `INSERT INTO agent_events (id, run_id, seq, type, payload, created_at) VALUES ($1,$2,$3,$4,$5,$6)`,
		ev.ID, ev.RunID, ev.Seq, ev.Type, ev.Payload, ev.CreatedAt)
	return err
}

func (p *PostgresStore) ListAgentEvents(ctx context.Context, runID string) ([]*domain.AgentEvent, error) {
	rows, err := p.pool.Query(ctx, `SELECT id, run_id, seq, type, payload, created_at FROM agent_events WHERE run_id=$1 ORDER BY seq ASC`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*domain.AgentEvent
	for rows.Next() {
		var ev domain.AgentEvent
		if err := rows.Scan(&ev.ID, &ev.RunID, &ev.Seq, &ev.Type, &ev.Payload, &ev.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, &ev)
	}
	return out, rows.Err()
}

func (p *PostgresStore) DeleteAgentEventsBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := p.pool.Exec(ctx, `DELETE FROM agent_events WHERE created_at < $1`, cutoff)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func (p *PostgresStore) RecordMemoryChange(ctx context.Context, c *domain.AgentMemoryChange) error {
	return recordMemoryChange(ctx, p.pool, c)
}

func recordMemoryChange(ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, c *domain.AgentMemoryChange) error {
	srcRaw, _ := json.Marshal(c.SourceTicketIDs)
	_, err := db.Exec(ctx, `
		INSERT INTO agent_memory_changes (id, project_id, role, git_commit, source_ticket_ids, actor, summary, rolled_back, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
		c.ID, c.ProjectID, string(c.Role), c.GitCommit, srcRaw, c.Actor, c.Summary, c.RolledBack, c.CreatedAt)
	return err
}

func (p *PostgresStore) ListMemoryChanges(ctx context.Context, projectID string, role domain.AgentRole, limit, offset int) ([]*domain.AgentMemoryChange, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT id, project_id, role, git_commit, source_ticket_ids, actor, summary, rolled_back, created_at
		FROM agent_memory_changes WHERE project_id=$1 AND ($2='' OR role=$2)
		ORDER BY created_at DESC, id DESC LIMIT $3 OFFSET $4`,
		projectID, string(role), limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]*domain.AgentMemoryChange, 0)
	for rows.Next() {
		var c domain.AgentMemoryChange
		var r string
		var srcRaw []byte
		if err := rows.Scan(&c.ID, &c.ProjectID, &r, &c.GitCommit, &srcRaw, &c.Actor, &c.Summary, &c.RolledBack, &c.CreatedAt); err != nil {
			return nil, err
		}
		c.Role = domain.AgentRole(r)
		_ = json.Unmarshal(srcRaw, &c.SourceTicketIDs)
		out = append(out, &c)
	}
	return out, rows.Err()
}

func (p *PostgresStore) CountMemoryChanges(ctx context.Context, projectID string, role domain.AgentRole) (int, error) {
	var total int
	err := p.pool.QueryRow(ctx, `SELECT COUNT(*) FROM agent_memory_changes WHERE project_id=$1 AND ($2='' OR role=$2)`,
		projectID, string(role)).Scan(&total)
	return total, err
}

func (p *PostgresStore) LastMemoryReflectionAt(ctx context.Context, projectID string, role domain.AgentRole) (time.Time, error) {
	var at time.Time
	err := p.pool.QueryRow(ctx, `
		SELECT created_at
		FROM agent_memory_changes
		WHERE project_id=$1 AND role=$2 AND actor='reflection'
		ORDER BY created_at DESC, id DESC
		LIMIT 1`,
		projectID, string(role)).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, nil
	}
	return at, err
}

func (p *PostgresStore) GetReleaseReviewState(ctx context.Context, projectID string) (*domain.ReleaseReviewState, error) {
	var st domain.ReleaseReviewState
	var raw []byte
	err := p.pool.QueryRow(ctx, `
		SELECT project_id, repo_states, last_run_id, summary, checked_at
		FROM project_release_reviews WHERE project_id=$1`,
		projectID).Scan(&st.ProjectID, &raw, &st.LastRunID, &st.Summary, &st.CheckedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &st.RepoStates)
	}
	if st.RepoStates == nil {
		st.RepoStates = []domain.RepoBranchState{}
	}
	return &st, nil
}

func (p *PostgresStore) SaveReleaseReviewState(ctx context.Context, state *domain.ReleaseReviewState) error {
	if state == nil || state.ProjectID == "" {
		return ErrInvalidInput
	}
	states := state.RepoStates
	if states == nil {
		states = []domain.RepoBranchState{}
	}
	raw, err := json.Marshal(states)
	if err != nil {
		return err
	}
	_, err = p.pool.Exec(ctx, `
		INSERT INTO project_release_reviews (project_id, repo_states, last_run_id, summary, checked_at)
		VALUES ($1,$2,$3,$4,$5)
		ON CONFLICT (project_id) DO UPDATE SET
			repo_states=EXCLUDED.repo_states,
			last_run_id=EXCLUDED.last_run_id,
			summary=EXCLUDED.summary,
			checked_at=EXCLUDED.checked_at`,
		state.ProjectID, raw, state.LastRunID, state.Summary, state.CheckedAt)
	return err
}

func (p *PostgresStore) CreateKBImportJob(ctx context.Context, j *domain.KBImportJob) error {
	srcRaw, _ := json.Marshal(j.SourceFiles)
	writtenRaw, _ := json.Marshal(j.WrittenDocs)
	skippedRaw, _ := json.Marshal(j.SkippedItems)
	warnRaw, _ := json.Marshal(j.Warnings)
	_, err := p.pool.Exec(ctx, `
		INSERT INTO kb_import_jobs (
			id, project_id, run_id, filename, archive_size, instructions, model, status, actor,
			source_files, written_docs, skipped_items, summary, warnings, error, steps, tokens_in, tokens_out,
			created_at, started_at, completed_at
		) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21)`,
		j.ID, j.ProjectID, j.RunID, j.Filename, j.ArchiveSize, j.Instructions, j.Model, string(j.Status), j.Actor,
		srcRaw, writtenRaw, skippedRaw, j.Summary, warnRaw, j.Error, j.Steps, j.TokensIn, j.TokensOut,
		j.CreatedAt, j.StartedAt, j.CompletedAt)
	if err != nil {
		return err
	}
	p.changes.emit(Change{Kind: "kb_import", ProjectID: j.ProjectID, RunID: j.RunID})
	return nil
}

func (p *PostgresStore) UpdateKBImportJob(ctx context.Context, j *domain.KBImportJob) error {
	srcRaw, _ := json.Marshal(j.SourceFiles)
	writtenRaw, _ := json.Marshal(j.WrittenDocs)
	skippedRaw, _ := json.Marshal(j.SkippedItems)
	warnRaw, _ := json.Marshal(j.Warnings)
	tag, err := p.pool.Exec(ctx, `
		UPDATE kb_import_jobs SET
			run_id=$2, model=$3, status=$4, source_files=$5, written_docs=$6, skipped_items=$7,
			summary=$8, warnings=$9, error=$10, steps=$11, tokens_in=$12, tokens_out=$13,
			started_at=$14, completed_at=$15
		WHERE id=$1`,
		j.ID, j.RunID, j.Model, string(j.Status), srcRaw, writtenRaw, skippedRaw,
		j.Summary, warnRaw, j.Error, j.Steps, j.TokensIn, j.TokensOut,
		j.StartedAt, j.CompletedAt)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	p.changes.emit(Change{Kind: "kb_import", ProjectID: j.ProjectID, RunID: j.RunID})
	return nil
}

func (p *PostgresStore) GetKBImportJob(ctx context.Context, id string) (*domain.KBImportJob, error) {
	return p.scanKBImportJob(p.pool.QueryRow(ctx, `
		SELECT id, project_id, run_id, filename, archive_size, instructions, model, status, actor,
			source_files, written_docs, skipped_items, summary, warnings, error, steps, tokens_in, tokens_out,
			created_at, started_at, completed_at
		FROM kb_import_jobs WHERE id=$1`, id))
}

func (p *PostgresStore) ListKBImportJobs(ctx context.Context, projectID string) ([]*domain.KBImportJob, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT id, project_id, run_id, filename, archive_size, instructions, model, status, actor,
			source_files, written_docs, skipped_items, summary, warnings, error, steps, tokens_in, tokens_out,
			created_at, started_at, completed_at
		FROM kb_import_jobs WHERE ($1='' OR project_id=$1) ORDER BY created_at DESC`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*domain.KBImportJob
	for rows.Next() {
		j, err := p.scanKBImportJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func (p *PostgresStore) scanKBImportJob(row pgx.Row) (*domain.KBImportJob, error) {
	var j domain.KBImportJob
	var status string
	var srcRaw, writtenRaw, skippedRaw, warnRaw []byte
	if err := row.Scan(
		&j.ID, &j.ProjectID, &j.RunID, &j.Filename, &j.ArchiveSize, &j.Instructions, &j.Model, &status, &j.Actor,
		&srcRaw, &writtenRaw, &skippedRaw, &j.Summary, &warnRaw, &j.Error, &j.Steps, &j.TokensIn, &j.TokensOut,
		&j.CreatedAt, &j.StartedAt, &j.CompletedAt,
	); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	j.Status = domain.KBImportStatus(status)
	_ = json.Unmarshal(srcRaw, &j.SourceFiles)
	_ = json.Unmarshal(writtenRaw, &j.WrittenDocs)
	_ = json.Unmarshal(skippedRaw, &j.SkippedItems)
	_ = json.Unmarshal(warnRaw, &j.Warnings)
	return &j, nil
}

// llmUsageSource is every usage record: each call, plus the runs recorded
// before llm_calls, which carry tokens but no calls (shortcut).
// Day is the Beijing calendar day.
const llmUsageSource = `
	SELECT (created_at AT TIME ZONE 'Asia/Shanghai')::date AS day, ticket_id, model, role, 1 AS calls,
		tokens_in, cached_tokens_in, tokens_out
	FROM llm_calls
	UNION ALL
	SELECT (r.started_at AT TIME ZONE 'Asia/Shanghai')::date, r.ticket_id, r.model, r.role, 0,
		r.tokens_in, 0, r.tokens_out
	FROM agent_runs r
	WHERE (r.tokens_in <> 0 OR r.tokens_out <> 0)
		AND NOT EXISTS (SELECT 1 FROM llm_calls c WHERE c.run_id = r.id)`

const llmUsageColumns = `to_char(day, 'YYYY-MM-DD'), model, role, calls, tokens_in, cached_tokens_in, tokens_out`

// llmUsageSumColumns is llmUsageColumns for rows that are still summed per day, model and role.
const llmUsageSumColumns = `to_char(day, 'YYYY-MM-DD'), model, role, sum(calls), sum(tokens_in), sum(cached_tokens_in), sum(tokens_out)`

// AppendLLMCall stores one call and adds it to both usage rollups in the same
// transaction, so the rollups cannot drift from llm_calls.
func (p *PostgresStore) AppendLLMCall(ctx context.Context, c *domain.LLMCall) error {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		INSERT INTO llm_calls (id, project_id, ticket_id, run_id, role, profile, model, tokens_in, cached_tokens_in, tokens_out, created_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`,
		c.ID, c.ProjectID, c.TicketID, c.RunID, string(c.Role), c.Profile, c.Model, c.TokensIn, c.CachedTokensIn, c.TokensOut, c.CreatedAt); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO llm_usage_daily (day, role, model, calls, tokens_in, cached_tokens_in, tokens_out)
		VALUES (($1::timestamptz AT TIME ZONE 'Asia/Shanghai')::date, $2, $3, 1, $4, $5, $6)
		ON CONFLICT (day, role, model) DO UPDATE SET
			calls = llm_usage_daily.calls + 1,
			tokens_in = llm_usage_daily.tokens_in + EXCLUDED.tokens_in,
			cached_tokens_in = llm_usage_daily.cached_tokens_in + EXCLUDED.cached_tokens_in,
			tokens_out = llm_usage_daily.tokens_out + EXCLUDED.tokens_out`,
		c.CreatedAt, string(c.Role), c.Model, c.TokensIn, c.CachedTokensIn, c.TokensOut); err != nil {
		return err
	}
	if c.Role != domain.AgentRoleTicket || c.TicketID == "" {
		return tx.Commit(ctx)
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO llm_usage_by_ticket (ticket_id, calls, tokens_in, cached_tokens_in, tokens_out)
		VALUES ($1, 1, $2, $3, $4)
		ON CONFLICT (ticket_id) DO UPDATE SET
			calls = llm_usage_by_ticket.calls + 1,
			tokens_in = llm_usage_by_ticket.tokens_in + EXCLUDED.tokens_in,
			cached_tokens_in = llm_usage_by_ticket.cached_tokens_in + EXCLUDED.cached_tokens_in,
			tokens_out = llm_usage_by_ticket.tokens_out + EXCLUDED.tokens_out`,
		c.TicketID, c.TokensIn, c.CachedTokensIn, c.TokensOut); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// SumLLMUsage reads the day rollup. A ticket report has no rollup to read and
// sums that ticket's raw rows instead.
func (p *PostgresStore) SumLLMUsage(ctx context.Context, f LLMUsageFilter) ([]LLMUsage, error) {
	var rows pgx.Rows
	var err error
	if f.TicketID == "" {
		rows, err = p.pool.Query(ctx, `SELECT `+llmUsageColumns+` FROM llm_usage_daily ORDER BY day, model, role`)
	} else {
		rows, err = p.pool.Query(ctx, `
			SELECT `+llmUsageSumColumns+` FROM (`+llmUsageSource+`) u
			WHERE ticket_id = $1 AND role = $2
			GROUP BY day, model, role
			ORDER BY day, model, role`, f.TicketID, domain.AgentRoleTicket)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LLMUsage
	for rows.Next() {
		var u LLMUsage
		if err := rows.Scan(&u.Day, &u.Model, &u.Role, &u.Calls, &u.TokensIn, &u.CachedTokensIn, &u.TokensOut); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func (p *PostgresStore) SumLLMUsageByTicket(ctx context.Context) ([]TicketLLMUsage, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT ticket_id, calls, tokens_in, cached_tokens_in, tokens_out
		FROM llm_usage_by_ticket ORDER BY ticket_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TicketLLMUsage
	for rows.Next() {
		var u TicketLLMUsage
		if err := rows.Scan(&u.TicketID, &u.Calls, &u.TokensIn, &u.CachedTokensIn, &u.TokensOut); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// AppendLLMCall keeps llm_usage_daily and llm_usage_by_ticket in step with
// llm_calls. Nothing recomputes them afterwards: usage figures are for
// reference, and calls recorded before the rollups existed are not backfilled.

func (p *PostgresStore) GetAgentRunProjectID(ctx context.Context, runID string) (string, error) {
	var projectID string
	err := p.pool.QueryRow(ctx, `SELECT project_id FROM agent_runs WHERE id=$1`, runID).Scan(&projectID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	return projectID, err
}

func (p *PostgresStore) ClaimTicketAgentEvent(ctx context.Context, now, until time.Time, token string) (*domain.TicketEvent, error) {
	var ev domain.TicketEvent
	err := p.pool.QueryRow(ctx, `
		WITH candidate AS (
			SELECT e.id FROM ticket_events e
			WHERE e.agent_trigger <> '' AND NOT e.agent_completed
			  AND (e.lease_until IS NULL OR e.lease_until <= $1)
			  AND NOT EXISTS (
				SELECT 1 FROM ticket_events earlier
				WHERE earlier.ticket_id=e.ticket_id AND earlier.agent_trigger <> '' AND NOT earlier.agent_completed
				  AND ((earlier.created_at, earlier.id) < (e.created_at, e.id) OR earlier.lease_until > $1)
			  )
			ORDER BY e.created_at, e.id LIMIT 1 FOR UPDATE OF e SKIP LOCKED
		)
		UPDATE ticket_events e SET lease_token=$2, lease_until=$3 FROM candidate
		WHERE e.id=candidate.id
		RETURNING e.id, e.ticket_id, e.type, e.actor, e.payload, e.created_at, e.agent_trigger`,
		now, token, until).Scan(&ev.ID, &ev.TicketID, &ev.Type, &ev.Actor, &ev.Payload, &ev.CreatedAt, &ev.AgentTrigger)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &ev, err
}

const steeringTriggersSQL = "('ticket.message_appended', 'ticket.tech_assist_replied', 'ticket.supplement_received')"

func (p *PostgresStore) ListTicketSteeringEvents(ctx context.Context, ticketID string) ([]*domain.TicketEvent, error) {
	rows, err := p.pool.Query(ctx, `
		SELECT id, ticket_id, type, actor, payload, created_at, agent_trigger, agent_input_revision
		FROM ticket_events WHERE ticket_id=$1 AND NOT agent_completed AND agent_trigger <> '' AND agent_trigger IN `+steeringTriggersSQL+`
		ORDER BY created_at, id`, ticketID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (*domain.TicketEvent, error) {
		var ev domain.TicketEvent
		err := row.Scan(&ev.ID, &ev.TicketID, &ev.Type, &ev.Actor, &ev.Payload, &ev.CreatedAt, &ev.AgentTrigger, &ev.AgentInputRevision)
		return &ev, err
	})
}

func (p *PostgresStore) RenewTicketAgentLease(ctx context.Context, id, token string, until time.Time) error {
	tag, err := p.pool.Exec(ctx, `UPDATE ticket_events SET lease_until=$3
		WHERE id=$1 AND lease_token=$2 AND NOT agent_completed`, id, token, until)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrConflict
	}
	return err
}

func (p *PostgresStore) CompleteTicketAgentEvent(ctx context.Context, id, token string, steeredIDs ...string) error {
	var completed string
	err := p.pool.QueryRow(ctx, `
		WITH anchor AS (
			UPDATE ticket_events SET agent_completed=TRUE
			WHERE id=$1 AND lease_token=$2 AND NOT agent_completed RETURNING ticket_id
		), steered AS (
			UPDATE ticket_events e SET agent_completed=TRUE FROM anchor
			WHERE e.ticket_id=anchor.ticket_id AND e.id<>$1 AND e.id=ANY($3::text[])
				AND NOT e.agent_completed AND e.agent_trigger IN `+steeringTriggersSQL+`
		)
		SELECT ticket_id FROM anchor`, id, token, steeredIDs).Scan(&completed)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrConflict
	}
	return err
}

func (p *PostgresStore) CreateSession(ctx context.Context, token, userID string, expiresAt time.Time) error {
	_, err := p.pool.Exec(ctx, `
		INSERT INTO auth_sessions (token, user_id, expires_at)
		VALUES ($1, $2, $3)
		ON CONFLICT (token) DO UPDATE SET user_id=EXCLUDED.user_id, expires_at=EXCLUDED.expires_at`,
		token, userID, expiresAt)
	return err
}

func (p *PostgresStore) GetSession(ctx context.Context, token string) (string, time.Time, error) {
	var userID string
	var expiresAt time.Time
	err := p.pool.QueryRow(ctx, `SELECT user_id, expires_at FROM auth_sessions WHERE token=$1`, token).Scan(&userID, &expiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", time.Time{}, ErrNotFound
	}
	return userID, expiresAt, err
}

func (p *PostgresStore) DeleteSession(ctx context.Context, token string) error {
	_, err := p.pool.Exec(ctx, `DELETE FROM auth_sessions WHERE token=$1`, token)
	return err
}

func (p *PostgresStore) FailInterruptedRuns(ctx context.Context, reason string) (int, error) {
	now := time.Now().UTC()
	tag1, err := p.pool.Exec(ctx, `
		UPDATE kb_import_jobs
		SET status='failed', error=$1, completed_at=$2
		WHERE status IN ('queued', 'running')`, reason, now)
	if err != nil {
		return 0, err
	}
	tag2, err := p.pool.Exec(ctx, `
		UPDATE agent_runs
		SET status='failed', stop_reason='interrupted', ended_at=$1
		WHERE status='running'`, now)
	if err != nil {
		return int(tag1.RowsAffected()), err
	}
	tag3, err := p.pool.Exec(ctx, `
		UPDATE project_versions
		SET review_status='failed', review_error=$1, reviewed_at=$2
		WHERE review_status IN ('pending', 'running')`, reason, now)
	if err != nil {
		return int(tag1.RowsAffected() + tag2.RowsAffected()), err
	}
	return int(tag1.RowsAffected() + tag2.RowsAffected() + tag3.RowsAffected()), nil
}
