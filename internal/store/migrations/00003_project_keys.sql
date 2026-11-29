-- Retain project keys so a new project cannot inherit files from a deleted one.
CREATE TABLE IF NOT EXISTS project_keys (
  key TEXT PRIMARY KEY
);

INSERT INTO project_keys (key)
SELECT upper(key) FROM projects
ON CONFLICT DO NOTHING;
