CREATE TABLE IF NOT EXISTS project_versions (
  id TEXT PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
  version TEXT NOT NULL,
  repo_refs JSONB NOT NULL DEFAULT '[]'::jsonb,
  review_status TEXT NOT NULL DEFAULT 'pending',
  review_run_id TEXT NOT NULL DEFAULT '',
  review_error TEXT NOT NULL DEFAULT '',
  summary TEXT NOT NULL DEFAULT '',
  review_items JSONB NOT NULL DEFAULT '[]'::jsonb,
  reviewed_at TIMESTAMPTZ,
  created_by TEXT NOT NULL DEFAULT '',
  created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_project_versions_project_version
  ON project_versions (project_id, version);

CREATE INDEX IF NOT EXISTS idx_project_versions_project
  ON project_versions (project_id, created_at DESC, id DESC);

COMMENT ON TABLE project_versions IS '项目的产品版本：各仓库对应的代码引用，以及对该版本变更的知识库与角色记忆复核结果';
COMMENT ON COLUMN project_versions.id IS '版本记录 ID';
COMMENT ON COLUMN project_versions.project_id IS '所属项目';
COMMENT ON COLUMN project_versions.version IS '产品版本号，同一项目内递增且唯一';
COMMENT ON COLUMN project_versions.repo_refs IS '各仓库在本版本的引用、解析后的提交、上一版本的提交与区间提交数 JSON';
COMMENT ON COLUMN project_versions.review_status IS '复核状态：pending、running、completed、failed、skipped';
COMMENT ON COLUMN project_versions.review_run_id IS '最近一次复核的 Agent 运行 ID';
COMMENT ON COLUMN project_versions.review_error IS '最近一次复核失败的原因';
COMMENT ON COLUMN project_versions.summary IS '最近一次复核的总结';
COMMENT ON COLUMN project_versions.review_items IS '逐条复核结论 JSON：对象、结论、理由、证据';
COMMENT ON COLUMN project_versions.reviewed_at IS '最近一次复核结束时间，UTC';
COMMENT ON COLUMN project_versions.created_by IS '创建人';
COMMENT ON COLUMN project_versions.created_at IS '创建时间，UTC';
