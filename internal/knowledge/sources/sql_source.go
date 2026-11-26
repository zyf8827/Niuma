package sources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"mendora/internal/harness/tool"
)

var (
	ErrUnsafeSQL      = errors.New("sql rejected: only single read-only SELECT/WITH/EXPLAIN statements are allowed")
	ErrTableForbidden = errors.New("sql rejected: table not in allowlist")
)

var (
	forbiddenSQLRe = regexp.MustCompile(`(?i)\b(INSERT|UPDATE|DELETE|DROP|ALTER|TRUNCATE|CREATE|GRANT|REVOKE|COPY|EXECUTE|CALL|VACUUM|MERGE|DO)\b`)
	limitRe        = regexp.MustCompile(`(?i)\bLIMIT\s+\d+`)
	tableRefRe     = regexp.MustCompile(`(?i)\b(?:FROM|JOIN)\s+([a-zA-Z_][a-zA-Z0-9_.]*)`)
)

// ValidateReadOnlySQL enforces strict read-only SQL safety:
// 1. Single statement only (no semicolons inside query)
// 2. Must start with SELECT, WITH, or EXPLAIN
// 3. Rejects any DML/DDL keywords
// 4. Optional table allowlist check
// 5. Automatically appends LIMIT if missing
func ValidateReadOnlySQL(raw string, allowTables []string, maxRows int) (string, error) {
	if maxRows <= 0 {
		maxRows = 200
	}
	q := strings.TrimSpace(raw)
	q = strings.TrimRight(q, "; \t\r\n")
	if q == "" {
		return "", ErrUnsafeSQL
	}
	if strings.Contains(q, ";") {
		return "", fmt.Errorf("%w: multiple statements prohibited", ErrUnsafeSQL)
	}
	upper := strings.ToUpper(q)
	if !strings.HasPrefix(upper, "SELECT") && !strings.HasPrefix(upper, "WITH") && !strings.HasPrefix(upper, "EXPLAIN") {
		return "", ErrUnsafeSQL
	}
	if forbiddenSQLRe.MatchString(q) {
		return "", ErrUnsafeSQL
	}
	if len(allowTables) > 0 {
		allowed := make(map[string]bool, len(allowTables))
		for _, t := range allowTables {
			allowed[strings.ToLower(strings.TrimSpace(t))] = true
		}
		for _, m := range tableRefRe.FindAllStringSubmatch(q, -1) {
			tbl := strings.ToLower(m[1])
			if !allowed[tbl] {
				return "", fmt.Errorf("%w: %s", ErrTableForbidden, tbl)
			}
		}
	}
	if !strings.HasPrefix(upper, "EXPLAIN") && !limitRe.MatchString(q) {
		q = fmt.Sprintf("%s LIMIT %d", q, maxRows)
	}
	return q, nil
}

type SQLSourceConfig struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	DSN         string   `json:"dsn"`
	AllowTables []string `json:"allow_tables,omitempty"`
	MaxRows     int      `json:"max_rows"`
	TimeoutSec  int      `json:"timeout_sec"`
}

type SQLSource struct {
	cfg SQLSourceConfig
}

func NewSQLSource(cfg SQLSourceConfig) *SQLSource {
	if cfg.MaxRows <= 0 {
		cfg.MaxRows = 200
	}
	if cfg.TimeoutSec <= 0 {
		cfg.TimeoutSec = 10
	}
	return &SQLSource{cfg: cfg}
}

func (s *SQLSource) ID() string       { return s.cfg.ID }
func (s *SQLSource) Kind() string     { return "sql" }
func (s *SQLSource) Mode() Mode       { return ModeLive }
func (s *SQLSource) Describe() string { return s.cfg.Description }

func (s *SQLSource) Test(ctx context.Context) error {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	pool, err := pgxpool.New(cctx, s.cfg.DSN)
	if err != nil {
		return err
	}
	defer pool.Close()
	return pool.Ping(cctx)
}

func (s *SQLSource) Query(ctx context.Context, rawSQL string) ([]map[string]any, error) {
	safeSQL, err := ValidateReadOnlySQL(rawSQL, s.cfg.AllowTables, s.cfg.MaxRows)
	if err != nil {
		return nil, err
	}
	cctx, cancel := context.WithTimeout(ctx, time.Duration(s.cfg.TimeoutSec)*time.Second)
	defer cancel()

	pool, err := pgxpool.New(cctx, s.cfg.DSN)
	if err != nil {
		return nil, err
	}
	defer pool.Close()

	tx, err := pool.BeginTx(cctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(cctx)

	_, _ = tx.Exec(cctx, fmt.Sprintf("SET LOCAL statement_timeout = '%ds'", s.cfg.TimeoutSec))
	rows, err := tx.Query(cctx, safeSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	descs := rows.FieldDescriptions()
	var results []map[string]any
	for rows.Next() {
		vals, err := rows.Values()
		if err != nil {
			return nil, err
		}
		rowMap := make(map[string]any, len(descs))
		for i, d := range descs {
			rowMap[string(d.Name)] = vals[i]
		}
		results = append(results, rowMap)
		if len(results) >= s.cfg.MaxRows {
			break
		}
	}
	return results, rows.Err()
}

func (s *SQLSource) Tools() []tool.Tool {
	return []tool.Tool{&sqlQueryTool{src: s}}
}

type sqlQueryTool struct{ src *SQLSource }

func (t *sqlQueryTool) Name() string { return "sql_query_" + t.src.cfg.Name }
func (t *sqlQueryTool) Description() string {
	return fmt.Sprintf("对外部只读数据源 %s 执行 SELECT 查询（强制只读事务、超时与行数限制）：%s", t.src.cfg.Name, t.src.cfg.Description)
}
func (t *sqlQueryTool) Permission() tool.Permission { return tool.PermExternal }
func (t *sqlQueryTool) Yields() bool                { return false }
func (t *sqlQueryTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"sql":{"type":"string"}},"required":["sql"]}`)
}
func (t *sqlQueryTool) Run(ctx context.Context, args json.RawMessage, _ *tool.Env) (tool.Result, error) {
	var in struct{ SQL string `json:"sql"` }
	if err := json.Unmarshal(args, &in); err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	rows, err := t.src.Query(ctx, in.SQL)
	if err != nil {
		return tool.Result{Output: err.Error(), IsError: true}, nil
	}
	b, _ := json.Marshal(rows)
	return tool.Result{Output: string(b)}, nil
}
