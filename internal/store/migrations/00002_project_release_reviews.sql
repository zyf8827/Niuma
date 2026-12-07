CREATE TABLE IF NOT EXISTS project_release_reviews (
  project_id TEXT PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
  repo_states JSONB NOT NULL DEFAULT '[]'::jsonb,
  last_run_id TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '',
  checked_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

COMMENT ON TABLE project_release_reviews IS '项目最近一次基于代码分支变化的未解决事项复核基线';
COMMENT ON COLUMN project_release_reviews.project_id IS '所属项目';
COMMENT ON COLUMN project_release_reviews.repo_states IS '各配置仓库生产分支、提交哈希及可达标签快照 JSON';
COMMENT ON COLUMN project_release_reviews.last_run_id IS '最近一次触发复核的 Agent 运行 ID';
COMMENT ON COLUMN project_release_reviews.summary IS '最近一次复核总结';
COMMENT ON COLUMN project_release_reviews.checked_at IS '基线记录时间，UTC';
