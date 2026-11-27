CREATE TABLE IF NOT EXISTS qa_records (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  question TEXT NOT NULL,
  status TEXT NOT NULL,
  conclusion TEXT NOT NULL,
  transfer_failed BOOLEAN NOT NULL DEFAULT FALSE,
  tokens_in INT NOT NULL DEFAULT 0,
  cached_tokens_in INT NOT NULL DEFAULT 0,
  tokens_out INT NOT NULL DEFAULT 0,
  created_at TIMESTAMPTZ NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_qa_records_project_created
  ON qa_records (project_id, created_at DESC, id DESC);

CREATE UNIQUE INDEX IF NOT EXISTS idx_ticket_events_qa_handoff
  ON ticket_events ((payload->>'qa_run_id'))
  WHERE type = 'qa_handoff';
