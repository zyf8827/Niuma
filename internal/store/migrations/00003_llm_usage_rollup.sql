-- Usage reports read these rollups instead of scanning llm_calls. AppendLLMCall
-- updates them in the same transaction as the call, so they stay in step with it.
-- Calls recorded before this migration are not backfilled.

-- Per ticket lookups and the check for runs that predate llm_calls.
CREATE INDEX IF NOT EXISTS idx_llm_calls_run ON llm_calls (run_id);
CREATE INDEX IF NOT EXISTS idx_agent_runs_ticket ON agent_runs (ticket_id);

-- One row per Beijing calendar day, role and model.
CREATE TABLE IF NOT EXISTS llm_usage_daily (
  day DATE NOT NULL,
  role TEXT NOT NULL DEFAULT '',
  model TEXT NOT NULL DEFAULT '',
  calls BIGINT NOT NULL DEFAULT 0,
  tokens_in BIGINT NOT NULL DEFAULT 0,
  cached_tokens_in BIGINT NOT NULL DEFAULT 0,
  tokens_out BIGINT NOT NULL DEFAULT 0,
  PRIMARY KEY (day, role, model)
);

-- One row per ticket, counting only its ticket agent.
CREATE TABLE IF NOT EXISTS llm_usage_by_ticket (
  ticket_id TEXT PRIMARY KEY,
  calls BIGINT NOT NULL DEFAULT 0,
  tokens_in BIGINT NOT NULL DEFAULT 0,
  cached_tokens_in BIGINT NOT NULL DEFAULT 0,
  tokens_out BIGINT NOT NULL DEFAULT 0
);
