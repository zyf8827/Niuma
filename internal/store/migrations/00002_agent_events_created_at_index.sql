CREATE INDEX IF NOT EXISTS idx_agent_events_created_at ON agent_events(created_at);

COMMENT ON INDEX idx_agent_events_created_at IS '按写入时间清理过期运行明细时使用';
