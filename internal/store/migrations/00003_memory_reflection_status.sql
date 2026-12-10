ALTER TABLE tickets ADD COLUMN IF NOT EXISTS status_revision BIGINT NOT NULL DEFAULT 0;

CREATE TABLE IF NOT EXISTS memory_reflection_reviews (
  ticket_id TEXT NOT NULL REFERENCES tickets(id) ON DELETE CASCADE,
  role TEXT NOT NULL,
  status_revision BIGINT NOT NULL,
  PRIMARY KEY (ticket_id, role)
);

CREATE INDEX IF NOT EXISTS idx_tickets_reflection_status
  ON tickets (project_id, updated_at, id) WHERE status_revision > 0;

COMMENT ON COLUMN tickets.status_revision IS '最近一次实际状态迁移对应的工单 revision，0 表示未记录状态迁移';
COMMENT ON TABLE memory_reflection_reviews IS '各角色最近已评估的工单状态版本，包含评估后无需更新记忆的版本';
