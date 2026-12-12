ALTER TABLE project_versions ADD COLUMN IF NOT EXISTS is_current BOOLEAN NOT NULL DEFAULT FALSE;

-- The current version is the one the repositories' default branches follow, and a project that has versions
-- always has exactly one. Versions recorded before it could be chosen were listed newest first and read as
-- "the newest is current", so the newest record of each project starts out current. That names one row per
-- project, which is what the unique index below needs.
UPDATE project_versions AS v
SET is_current = TRUE
FROM (
  SELECT DISTINCT ON (project_id) id
  FROM project_versions
  ORDER BY project_id, created_at DESC, id DESC
) AS newest
WHERE v.id = newest.id;

CREATE UNIQUE INDEX IF NOT EXISTS idx_project_versions_current
  ON project_versions (project_id) WHERE is_current;

COMMENT ON COLUMN project_versions.is_current IS '是否当前版本：各仓库的默认分支跟随当前版本；每个项目至多一条，有版本记录时恰有一条';
